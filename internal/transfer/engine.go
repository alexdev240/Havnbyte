package transfer

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/s3gw"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/types"
)

// EventSink receives typed UI/operational events (SSE hub + incident notifier).
type EventSink func(evt types.UIEvent)

// IncidentSink receives incident transitions (opened/resolved).
type IncidentSink func(kind string, inc *types.Incident)

// Options configures the durable transfer Engine.
type Options struct {
	DB               *catalog.DB
	Keyring          *crypto.Keyring
	Staging          *staging.Store
	Drive            drive.Adapter
	ChunkSize        int64
	RemoteAckTimeout time.Duration
	PollInterval     time.Duration
	RootFolderName   string
	GlobalQuotaBytes int64
	MaxConcurrency   int
	JobLease         time.Duration
	EventSink        EventSink
	IncidentSink     IncidentSink
	Clock            func() time.Time
}

// Engine coordinates S3 requests, durable staging, resumable Drive uploads,
// verification, replacement, trash, cache eviction, and fresh-install recovery.
type Engine struct {
	db               *catalog.DB
	kr               *crypto.Keyring
	staging          *staging.Store
	drive            drive.Adapter
	chunkSize        int64
	remoteAckTimeout time.Duration
	pollInterval     time.Duration
	rootFolderName   string
	globalQuotaBytes int64
	maxConcurrency   int
	leaseSeconds     int64
	uploadLimitBps   atomic.Int64
	downloadLimitBps atomic.Int64
	eventSink        EventSink
	incidentSink     IncidentSink
	nowFn            func() time.Time

	keyLocksMu sync.Mutex
	keyLocks   map[string]*sync.Mutex

	driveMu      sync.Mutex
	rootFolderID string
	manifestMu   sync.Mutex

	wakeCh    chan struct{}
	waitersMu sync.Mutex
	waiters   map[string]chan error

	// Live transfer rate tracking (bytes transferred over recent window).
	uploadBytesTotal   atomic.Int64
	downloadBytesTotal atomic.Int64
	activeRatesMu      sync.Mutex
	activeJobRates     map[string]int64
	activeJobDone      map[string]int64

	// Optional test hook to swap Drive adapter at runtime (e.g. after OAuth setup/reconnect).
	adapterMu sync.RWMutex
	// Counts Drive connections, so a job can tell that its attempt used an outdated one.
	driveConnects atomic.Int64
}

// NewEngine creates a new durable transfer Engine.
func NewEngine(opts Options) *Engine {
	cs := opts.ChunkSize
	if cs <= 0 {
		cs = drive.DefaultChunkSize
	}
	// Ensure Google Drive 256 KiB chunk alignment.
	if cs%drive.ResumableChunkAlign != 0 {
		cs = ((cs + drive.ResumableChunkAlign - 1) / drive.ResumableChunkAlign) * drive.ResumableChunkAlign
	}
	timeout := opts.RemoteAckTimeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	rootName := opts.RootFolderName
	if rootName == "" {
		rootName = "Havnbyte"
	}
	conc := opts.MaxConcurrency
	if conc <= 0 {
		conc = 2
	}
	lease := int64(opts.JobLease / time.Second)
	if lease <= 0 {
		lease = 120
	}
	nowFn := opts.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Engine{
		db:               opts.DB,
		kr:               opts.Keyring,
		staging:          opts.Staging,
		drive:            opts.Drive,
		chunkSize:        cs,
		remoteAckTimeout: timeout,
		pollInterval:     poll,
		rootFolderName:   rootName,
		globalQuotaBytes: opts.GlobalQuotaBytes,
		maxConcurrency:   conc,
		leaseSeconds:     lease,
		eventSink:        opts.EventSink,
		incidentSink:     opts.IncidentSink,
		nowFn:            nowFn,
		keyLocks:         make(map[string]*sync.Mutex),
		wakeCh:           make(chan struct{}, 1),
		waiters:          make(map[string]chan error),
		activeJobRates:   make(map[string]int64),
		activeJobDone:    make(map[string]int64),
	}
}

// SetDriveAdapter swaps the active Drive adapter (e.g. after OAuth connect/reconnect)
// and wakes any paused auth jobs.
func (e *Engine) SetDriveAdapter(ctx context.Context, a drive.Adapter) {
	e.adapterMu.Lock()
	e.drive = a
	e.adapterMu.Unlock()
	if a != nil {
		e.driveConnects.Add(1) // Before resuming: see the auth pause in processJob.
		_ = e.db.ResumePausedAuthJobs(ctx)
		e.wake()
	}
}

func (e *Engine) getDrive() drive.Adapter {
	e.adapterMu.RLock()
	defer e.adapterMu.RUnlock()
	return e.drive
}

// SetRateLimits dynamically updates upload/download bandwidth limits (bytes/sec, 0=unlimited).
func (e *Engine) SetRateLimits(uploadBps, downloadBps int64) {
	e.uploadLimitBps.Store(uploadBps)
	e.downloadLimitBps.Store(downloadBps)
}

// Counters returns cumulative bytes uploaded and downloaded since start.
func (e *Engine) Counters() (uploaded, downloaded int64) {
	return e.uploadBytesTotal.Load(), e.downloadBytesTotal.Load()
}

// JobLiveProgress returns live bytes done and bytes/sec for an active job.
func (e *Engine) JobLiveProgress(jobID string) (done, rate int64) {
	e.activeRatesMu.Lock()
	defer e.activeRatesMu.Unlock()
	return e.activeJobDone[jobID], e.activeJobRates[jobID]
}

// SetGlobalQuota updates the global max managed storage quota (0=unlimited).
func (e *Engine) SetGlobalQuota(bytes int64) {
	e.globalQuotaBytes = bytes
}

func (e *Engine) emit(eventType string, payload any) {
	if e.eventSink != nil {
		e.eventSink(types.UIEvent{Type: eventType, TS: e.nowFn().Unix(), Payload: payload})
	}
}

func (e *Engine) lockKey(bucketID, key string) func() {
	k := bucketID + "\x00" + key
	e.keyLocksMu.Lock()
	m, ok := e.keyLocks[k]
	if !ok {
		m = &sync.Mutex{}
		e.keyLocks[k] = m
	}
	e.keyLocksMu.Unlock()
	m.Lock()
	return m.Unlock
}

func (e *Engine) wake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *Engine) registerWaiter(jobID string) chan error {
	ch := make(chan error, 1)
	e.waitersMu.Lock()
	e.waiters[jobID] = ch
	e.waitersMu.Unlock()
	return ch
}

func (e *Engine) unregisterWaiter(jobID string) {
	e.waitersMu.Lock()
	delete(e.waiters, jobID)
	e.waitersMu.Unlock()
}

func (e *Engine) notifyWaiter(jobID string, err error) {
	e.waitersMu.Lock()
	ch, ok := e.waiters[jobID]
	delete(e.waiters, jobID)
	e.waitersMu.Unlock()
	if ok {
		ch <- err
		close(ch)
	}
}

// === s3gw.Backend Implementation ===

func (e *Engine) LookupCredential(ctx context.Context, accessKeyID string) (string, string, bool) {
	return e.db.LookupAccessKeySecret(ctx, e.kr, accessKeyID)
}

func (e *Engine) TouchCredential(ctx context.Context, keyID string) {
	e.db.TouchAccessKey(ctx, keyID)
}

func (e *Engine) CheckGrant(ctx context.Context, keyID, bucket string) (s3gw.Grant, bool, error) {
	cr, cw, cd, exists, err := e.db.GetBucketGrant(ctx, keyID, bucket)
	return s3gw.Grant{CanRead: cr, CanWrite: cw, CanDelete: cd}, exists, err
}

func (e *Engine) ListBuckets(ctx context.Context, keyID string) ([]s3gw.BucketInfo, error) {
	buckets, err := e.db.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	var out []s3gw.BucketInfo
	for _, b := range buckets {
		cr, cw, cd, _, err := e.db.GetBucketGrant(ctx, keyID, b.Name)
		if err != nil {
			continue
		}
		if cr || cw || cd {
			out = append(out, s3gw.BucketInfo{
				Name:      b.Name,
				Region:    b.Region,
				CreatedAt: time.Unix(b.CreatedAt, 0).UTC(),
			})
		}
	}
	return out, nil
}

func (e *Engine) HeadBucket(ctx context.Context, bucket string) (*s3gw.BucketInfo, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return nil, err
	}
	return &s3gw.BucketInfo{
		Name:      b.Name,
		Region:    b.Region,
		CreatedAt: time.Unix(b.CreatedAt, 0).UTC(),
	}, nil
}

func (e *Engine) checkQuotas(ctx context.Context, b *types.Bucket, addBytes int64) error {
	if addBytes <= 0 {
		return nil
	}
	if b.QuotaBytes > 0 && b.UsedBytes+addBytes > b.QuotaBytes {
		return fmt.Errorf("%w: bucket %s quota (%d bytes) would be exceeded", types.ErrQuotaExceeded, b.Name, b.QuotaBytes)
	}
	if e.globalQuotaBytes > 0 {
		all, err := e.db.ListBuckets(ctx)
		if err == nil {
			var used int64
			for _, bk := range all {
				used += bk.UsedBytes
			}
			if used+addBytes > e.globalQuotaBytes {
				return fmt.Errorf("%w: global quota (%d bytes) would be exceeded", types.ErrQuotaExceeded, e.globalQuotaBytes)
			}
		}
	}
	return nil
}

func (e *Engine) PutObject(ctx context.Context, in s3gw.PutInput) (*s3gw.ObjectMeta, error) {
	b, err := e.db.GetBucketByName(ctx, in.Bucket)
	if err != nil {
		return nil, err
	}
	if err := e.checkQuotas(ctx, b, in.ContentLen); err != nil {
		return nil, err
	}

	// Reserve disk space atomically; attempt safe cache eviction first if tight.
	res, err := e.staging.Reserve(in.ContentLen)
	if errors.Is(err, types.ErrInsufficientDisk) {
		_, _ = e.EvictVerifiedCache(ctx, 0, in.ContentLen)
		res, err = e.staging.Reserve(in.ContentLen)
	}
	if err != nil {
		return nil, err
	}
	defer res.Release()

	// Stream body into durable randomly-named immutable file (never joining key to path).
	staged, err := e.staging.WriteStream("objects", in.Body, in.ContentLen, res)
	if err != nil {
		return nil, err
	}
	if err := e.checkQuotas(ctx, b, staged.SizeBytes); err != nil {
		_ = e.staging.Remove(staged.RelPath)
		return nil, err
	}

	unlock := e.lockKey(b.ID, in.Key)
	gen, job, err := e.db.CreateStagedObjectAndJob(
		ctx, b.ID, in.Key,
		catalog.StagedFileRecord{
			ID:        staged.ID,
			RelPath:   staged.RelPath,
			Kind:      "object",
			BucketID:  b.ID,
			SizeBytes: staged.SizeBytes,
			SHA256Hex: staged.SHA256Hex,
			MD5Hex:    staged.MD5Hex,
		},
		staged.MD5Hex, in.ContentType, in.Metadata, b.AckMode,
	)
	unlock()
	if err != nil {
		_ = e.staging.Remove(staged.RelPath)
		return nil, err
	}

	e.emit("transfer.queued", job)

	// Opt-in local acknowledgement mode returns immediately AFTER durable fsync + catalog commit + queued job.
	if b.AckMode == types.AckModeLocal {
		e.wake()
		e.db.RecordAudit(ctx, "s3", in.Bucket, "object.put.local_ack", "object", in.Key, "ok", map[string]any{"size": staged.SizeBytes, "sha256": staged.SHA256Hex})
		return &s3gw.ObjectMeta{
			Key:          in.Key,
			Size:         staged.SizeBytes,
			ETag:         staged.MD5Hex,
			SHA256Hex:    staged.SHA256Hex,
			ContentType:  in.ContentType,
			LastModified: time.Unix(gen.UpdatedAt, 0).UTC(),
			Metadata:     in.Metadata,
			State:        types.GenLocalOnly,
		}, nil
	}

	// Default remote acknowledgement mode: wait for verified Drive upload.
	waitCh := e.registerWaiter(job.ID)
	e.wake()

	timer := time.NewTimer(e.remoteAckTimeout)
	defer timer.Stop()

	select {
	case jobErr := <-waitCh:
		if jobErr != nil {
			// Keep staged bytes & job for safe retry; never return early 200!
			return nil, jobErr
		}
		updated, err := e.db.GetGenerationByID(ctx, gen.ID)
		if err != nil {
			return nil, err
		}
		return &s3gw.ObjectMeta{
			Key:          in.Key,
			Size:         updated.SizeBytes,
			ETag:         updated.ETag,
			SHA256Hex:    updated.SHA256Hex,
			ContentType:  updated.ContentType,
			LastModified: time.Unix(updated.UpdatedAt, 0).UTC(),
			Metadata:     updated.Metadata,
			State:        updated.State,
		}, nil
	case <-timer.C:
		e.unregisterWaiter(job.ID)
		return nil, fmt.Errorf("%w: upload staged safely as job %s; retry later", types.ErrClientTimeout, job.ID)
	case <-ctx.Done():
		e.unregisterWaiter(job.ID)
		return nil, fmt.Errorf("%w: client cancelled while upload %s remains queued", types.ErrClientTimeout, job.ID)
	}
}

func (e *Engine) HeadObject(ctx context.Context, bucket, key string) (*s3gw.ObjectMeta, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return nil, err
	}
	gen, missingState, err := e.db.GetCurrentGeneration(ctx, b.ID, key)
	if err != nil {
		return nil, err
	}
	return &s3gw.ObjectMeta{
		Key:          gen.Key,
		Size:         gen.SizeBytes,
		ETag:         gen.ETag,
		SHA256Hex:    gen.SHA256Hex,
		ContentType:  gen.ContentType,
		LastModified: time.Unix(gen.UpdatedAt, 0).UTC(),
		Metadata:     gen.Metadata,
		State:        gen.State,
		MissingState: missingState,
	}, nil
}

func (e *Engine) GetObject(ctx context.Context, bucket, key string, rangeStart, rangeEnd int64) (io.ReadCloser, *s3gw.ObjectMeta, int64, int64, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	gen, missingState, err := e.db.GetCurrentGeneration(ctx, b.ID, key)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	start, end, err := resolveByteRange(gen.SizeBytes, rangeStart, rangeEnd)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	meta := &s3gw.ObjectMeta{
		Key:          gen.Key,
		Size:         gen.SizeBytes,
		ETag:         gen.ETag,
		SHA256Hex:    gen.SHA256Hex,
		ContentType:  gen.ContentType,
		LastModified: time.Unix(gen.UpdatedAt, 0).UTC(),
		Metadata:     gen.Metadata,
		State:        gen.State,
		MissingState: missingState,
	}

	// Prefer pinned local cache if present (works immediately for local_only and verified cached entries).
	if gen.StagedRelPath != "" {
		f, release, openErr := e.staging.OpenRead(gen.StagedRelPath)
		if openErr == nil {
			if gen.StagedFileID != "" {
				e.db.TouchStagedAccess(ctx, gen.StagedFileID)
			}
			if gen.SizeBytes == 0 {
				return &leasedReadCloser{rc: io.NopCloser(strings.NewReader("")), release: release}, meta, 0, 0, nil
			}
			if _, err := f.Seek(start, io.SeekStart); err != nil {
				release()
				return nil, nil, 0, 0, err
			}
			length := end - start + 1
			limited := &rateLimitedReader{
				ctx:     ctx,
				r:       io.LimitReader(f, length),
				limitFn: func() int64 { return e.downloadLimitBps.Load() },
				counter: &e.downloadBytesTotal,
			}
			return &leasedReadCloser{rc: limited, release: release}, meta, start, end, nil
		}
	}

	// Support immediate reads of locally-acknowledged multipart uploads before Drive completes.
	if gen.DriveFileID == "" {
		var uploadID string
		qErr := e.db.SQL().QueryRowContext(ctx,
			"SELECT upload_id FROM multipart_uploads WHERE completed_generation_id = ? LIMIT 1;",
			gen.ID,
		).Scan(&uploadID)
		if qErr == nil && uploadID != "" {
			parts, pErr := e.db.ListMultipartParts(ctx, uploadID)
			if pErr == nil && len(parts) > 0 {
				mr, mrErr := newMultiFileReader(e.staging, parts, start)
				if mrErr == nil {
					length := end - start + 1
					if gen.SizeBytes == 0 {
						length = 0
					}
					limited := &rateLimitedReader{
						ctx:     ctx,
						r:       io.LimitReader(mr, length),
						limitFn: func() int64 { return e.downloadLimitBps.Load() },
						counter: &e.downloadBytesTotal,
					}
					return &leasedReadCloser{rc: limited, release: func() { _ = mr.Close() }}, meta, start, end, nil
				}
			}
		}
		return nil, nil, 0, 0, types.ErrDriveUnavailable
	}
	drv := e.getDrive()
	if drv == nil {
		return nil, nil, 0, 0, types.ErrDriveAuth
	}
	rs, re := int64(-1), int64(-1)
	if rangeStart >= 0 || rangeEnd >= 0 {
		rs, re = start, end
	}
	rc, _, err := drv.Download(ctx, gen.DriveFileID, rs, re)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	limited := &rateLimitedReader{
		ctx:     ctx,
		r:       rc,
		limitFn: func() int64 { return e.downloadLimitBps.Load() },
		counter: &e.downloadBytesTotal,
	}
	return &leasedReadCloser{rc: limited, release: func() { _ = rc.Close() }}, meta, start, end, nil
}

func (e *Engine) ListObjects(ctx context.Context, in s3gw.ListInput) (*s3gw.ListOutput, error) {
	b, err := e.db.GetBucketByName(ctx, in.Bucket)
	if err != nil {
		return nil, err
	}
	all, err := e.db.ListObjects(ctx, b.ID, in.Prefix, false)
	if err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Key < all[j].Key })

	startAfter := in.ContinuationToken
	if startAfter == "" {
		startAfter = in.Marker
	}
	maxKeys := in.MaxKeys
	if maxKeys <= 0 {
		maxKeys = 1000
	}

	out := &s3gw.ListOutput{}
	seenPrefixes := make(map[string]bool)
	count := 0
	lastKey := ""

	for _, obj := range all {
		if startAfter != "" {
			if obj.Key <= startAfter {
				continue
			}
			// Fix delimiter pagination: if startAfter was a CommonPrefix ending with delimiter,
			// skip all objects under that already-emitted prefix to avoid infinite loops.
			if in.Delimiter != "" && strings.HasSuffix(startAfter, in.Delimiter) && strings.HasPrefix(obj.Key, startAfter) {
				continue
			}
		}
		if in.Delimiter != "" {
			rest := strings.TrimPrefix(obj.Key, in.Prefix)
			if idx := strings.Index(rest, in.Delimiter); idx >= 0 {
				cp := in.Prefix + rest[:idx+len(in.Delimiter)]
				if seenPrefixes[cp] {
					continue
				}
				if count >= maxKeys {
					out.IsTruncated = true
					out.NextToken = lastKey
					out.NextMarker = lastKey
					break
				}
				seenPrefixes[cp] = true
				out.CommonPrefixes = append(out.CommonPrefixes, cp)
				count++
				lastKey = cp
				continue
			}
		}
		if count >= maxKeys {
			out.IsTruncated = true
			out.NextToken = lastKey
			out.NextMarker = lastKey
			break
		}
		out.Objects = append(out.Objects, s3gw.ObjectMeta{
			Key:          obj.Key,
			Size:         obj.SizeBytes,
			ETag:         obj.ETag,
			SHA256Hex:    obj.SHA256,
			ContentType:  obj.ContentType,
			LastModified: time.Unix(obj.UpdatedAt, 0).UTC(),
			Metadata:     obj.Metadata,
			State:        obj.State,
		})
		count++
		lastKey = obj.Key
	}
	return out, nil
}

func (e *Engine) DeleteObject(ctx context.Context, bucket, key string) error {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return err
	}
	unlock := e.lockKey(b.ID, key)
	driveIDs, err := e.db.MarkObjectDeleted(ctx, b.ID, key)
	unlock()
	if err != nil {
		return err
	}
	for _, fid := range driveIDs {
		_ = e.db.EnqueueTrashJob(ctx, b.ID, key, fid)
	}
	e.db.RecordAudit(ctx, "s3", bucket, "object.delete", "object", key, "ok", map[string]any{"trashedFiles": len(driveIDs)})
	e.wake()
	return nil
}

func (e *Engine) CreateMultipartUpload(ctx context.Context, bucket, key, contentType string, metadata map[string]string) (string, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return "", err
	}
	return e.db.CreateMultipartUpload(ctx, b.ID, key, contentType, metadata)
}

func (e *Engine) UploadPart(ctx context.Context, bucket, key, uploadID string, partNumber int, contentLen int64, body io.Reader) (*s3gw.MultipartPart, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return nil, err
	}
	u, err := e.db.GetMultipartUpload(ctx, uploadID)
	if err != nil || u.BucketID != b.ID || u.Key != key || u.State != "open" {
		return nil, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	res, err := e.staging.Reserve(contentLen)
	if errors.Is(err, types.ErrInsufficientDisk) {
		_, _ = e.EvictVerifiedCache(ctx, 0, contentLen)
		res, err = e.staging.Reserve(contentLen)
	}
	if err != nil {
		return nil, err
	}
	defer res.Release()

	staged, err := e.staging.WriteStream("parts", body, contentLen, res)
	if err != nil {
		return nil, err
	}
	oldPath, err := e.db.UpsertMultipartPart(ctx, uploadID, partNumber, catalog.StagedFileRecord{
		ID:        staged.ID,
		RelPath:   staged.RelPath,
		Kind:      "part",
		BucketID:  b.ID,
		SizeBytes: staged.SizeBytes,
		SHA256Hex: staged.SHA256Hex,
		MD5Hex:    staged.MD5Hex,
	}, staged.MD5Hex)
	if err != nil {
		_ = e.staging.Remove(staged.RelPath)
		return nil, err
	}
	if oldPath != "" {
		_ = e.staging.Remove(oldPath)
	}
	return &s3gw.MultipartPart{
		PartNumber:   partNumber,
		Size:         staged.SizeBytes,
		ETag:         staged.MD5Hex,
		LastModified: e.nowFn().UTC(),
	}, nil
}

func (e *Engine) ListParts(ctx context.Context, bucket, key, uploadID string, marker, maxParts int) ([]s3gw.MultipartPart, bool, int, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return nil, false, 0, err
	}
	u, err := e.db.GetMultipartUpload(ctx, uploadID)
	if err != nil || u.BucketID != b.ID || u.Key != key {
		return nil, false, 0, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	all, err := e.db.ListMultipartParts(ctx, uploadID)
	if err != nil {
		return nil, false, 0, err
	}
	var out []s3gw.MultipartPart
	truncated := false
	nextMarker := 0
	for _, p := range all {
		if p.PartNumber <= marker {
			continue
		}
		if len(out) >= maxParts {
			truncated = true
			break
		}
		out = append(out, s3gw.MultipartPart{
			PartNumber:   p.PartNumber,
			Size:         p.SizeBytes,
			ETag:         p.ETag,
			LastModified: time.Unix(p.CreatedAt, 0).UTC(),
		})
		nextMarker = p.PartNumber
	}
	return out, truncated, nextMarker, nil
}

func (e *Engine) ListMultipartUploads(ctx context.Context, bucket, prefix string, maxUploads int) ([]s3gw.MultipartUploadInfo, bool, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return nil, false, err
	}
	recs, truncated, err := e.db.ListOpenMultipartUploads(ctx, b.ID, prefix, maxUploads)
	if err != nil {
		return nil, false, err
	}
	out := make([]s3gw.MultipartUploadInfo, len(recs))
	for i, r := range recs {
		out[i] = s3gw.MultipartUploadInfo{
			UploadID:  r.UploadID,
			Key:       r.Key,
			Initiated: time.Unix(r.CreatedAt, 0).UTC(),
		}
	}
	return out, truncated, nil
}

// CompleteMultipartUpload validates ordered parts and ETags, computes the whole-object
// SHA-256 by streaming through parts sequentially (ZERO full-file local copy!), and
// queues the sequential multipart upload worker. Repeated completion is idempotent.
func (e *Engine) CompleteMultipartUpload(ctx context.Context, bucket, key, uploadID string, parts []s3gw.CompletePart) (*s3gw.ObjectMeta, error) {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return nil, err
	}
	// Serialize concurrent CompleteMultipartUpload calls per uploadID.
	unlockMPU := e.lockKey("__mpu__", uploadID)
	defer unlockMPU()

	u, err := e.db.GetMultipartUpload(ctx, uploadID)
	if err != nil || u.BucketID != b.ID || u.Key != key {
		return nil, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	// Idempotent repeated completion.
	if u.State == "completed" && u.CompletedGenerationID != "" {
		gen, err := e.db.GetGenerationByID(ctx, u.CompletedGenerationID)
		if err == nil {
			return &s3gw.ObjectMeta{
				Key: gen.Key, Size: gen.SizeBytes, ETag: gen.ETag, SHA256Hex: gen.SHA256Hex,
				ContentType: gen.ContentType, LastModified: time.Unix(gen.UpdatedAt, 0).UTC(),
				Metadata: gen.Metadata, State: gen.State,
			}, nil
		}
	}
	if u.State == "completing" {
		return e.reattachMultipart(ctx, u)
	}
	if u.State != "open" {
		return nil, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: empty parts list", types.ErrInvalidInput)
	}

	stagedParts, err := e.db.ListMultipartParts(ctx, uploadID)
	if err != nil {
		return nil, err
	}
	byNum := make(map[int]catalog.MultipartPartRecord, len(stagedParts))
	for _, sp := range stagedParts {
		byNum[sp.PartNumber] = sp
	}

	// Validate strictly ascending order, ETag match, and compute whole-object SHA-256 + S3 multipart ETag.
	prev := 0
	var totalSize int64
	keepNums := make(map[int]bool, len(parts))
	etagHasher := md5.New()
	wholeSHA := sha256.New()
	buf := make([]byte, staging.StreamBufSize)
	for _, reqPart := range parts {
		if reqPart.PartNumber <= prev {
			return nil, fmt.Errorf("%w: part numbers must be strictly ascending", types.ErrInvalidInput)
		}
		prev = reqPart.PartNumber
		sp, ok := byNum[reqPart.PartNumber]
		if !ok {
			return nil, fmt.Errorf("%w: missing part %d", types.ErrInvalidInput, reqPart.PartNumber)
		}
		if strings.Trim(reqPart.ETag, `"`) != strings.Trim(sp.ETag, `"`) {
			return nil, fmt.Errorf("%w: part %d ETag mismatch", types.ErrInvalidInput, reqPart.PartNumber)
		}
		keepNums[reqPart.PartNumber] = true
		totalSize += sp.SizeBytes
		rawMD5, _ := hex.DecodeString(sp.MD5Hex)
		etagHasher.Write(rawMD5)

		f, release, err := e.staging.OpenRead(sp.StagedRelPath)
		if err != nil {
			return nil, err
		}
		_, copyErr := io.CopyBuffer(wholeSHA, f, buf)
		release()
		if copyErr != nil {
			return nil, copyErr
		}
	}

	if err := e.checkQuotas(ctx, b, totalSize); err != nil {
		return nil, err
	}

	// Prune any unselected uploaded parts so the background worker streams the exact subset.
	if dropPaths, pErr := e.db.PruneUnselectedMultipartParts(ctx, uploadID, keepNums); pErr == nil {
		for _, dp := range dropPaths {
			_ = e.staging.Remove(dp)
		}
	}

	multipartETag := fmt.Sprintf("%s-%d", hex.EncodeToString(etagHasher.Sum(nil)), len(parts))
	wholeSHAHex := hex.EncodeToString(wholeSHA.Sum(nil))

	unlock := e.lockKey(b.ID, key)
	gen, job, err := e.db.CreateMultipartGenerationAndJob(
		ctx, b.ID, key, uploadID, u.ContentType, u.Metadata, totalSize, multipartETag, wholeSHAHex, b.AckMode,
	)
	unlock()
	if err != nil {
		return nil, err
	}

	e.emit("transfer.queued", job)

	if b.AckMode == types.AckModeLocal {
		e.wake()
		return &s3gw.ObjectMeta{
			Key: key, Size: totalSize, ETag: multipartETag, SHA256Hex: wholeSHAHex,
			ContentType: u.ContentType, LastModified: time.Unix(gen.UpdatedAt, 0).UTC(),
			Metadata: u.Metadata, State: types.GenLocalOnly,
		}, nil
	}

	waitCh := e.registerWaiter(job.ID)
	e.wake()
	return e.awaitMultipart(ctx, job.ID, gen.ID, waitCh)
}

// reattachMultipart follows the job of a completion that was already accepted, so a client that
// retries after a timeout or a gateway restart gets the real outcome instead of an error.
// The caller holds the per-upload lock, so a job never has two waiters.
func (e *Engine) reattachMultipart(ctx context.Context, u *catalog.MultipartUploadRecord) (*s3gw.ObjectMeta, error) {
	var jobID string
	if err := e.db.SQL().QueryRowContext(ctx,
		"SELECT id FROM transfer_jobs WHERE upload_id = ? AND generation_id = ? ORDER BY created_at DESC LIMIT 1;",
		u.UploadID, u.CompletedGenerationID,
	).Scan(&jobID); err != nil {
		return nil, fmt.Errorf("%w: multipart upload has no transfer job", types.ErrConflict)
	}
	// Register before reading any state so a job that finishes in between is not missed.
	waitCh := e.registerWaiter(jobID)
	var state, lastErr string
	if err := e.db.SQL().QueryRowContext(ctx,
		"SELECT state, last_error FROM transfer_jobs WHERE id = ?;", jobID,
	).Scan(&state, &lastErr); err != nil {
		e.unregisterWaiter(jobID)
		return nil, err
	}
	switch state {
	case string(types.JobCompleted):
		e.unregisterWaiter(jobID)
		return e.multipartResult(ctx, u.CompletedGenerationID)
	case string(types.JobPausedAuth):
		e.unregisterWaiter(jobID)
		return nil, fmt.Errorf("%w: %s", types.ErrDriveAuth, lastErr)
	case string(types.JobPausedCapacity):
		e.unregisterWaiter(jobID)
		return nil, fmt.Errorf("%w: %s", types.ErrDriveQuota, lastErr)
	case string(types.JobFailed):
		e.unregisterWaiter(jobID)
		return nil, fmt.Errorf("%w: %s", types.ErrDriveUnavailable, lastErr)
	}
	e.wake()
	return e.awaitMultipart(ctx, jobID, u.CompletedGenerationID, waitCh)
}

func (e *Engine) awaitMultipart(ctx context.Context, jobID, genID string, waitCh <-chan error) (*s3gw.ObjectMeta, error) {
	timer := time.NewTimer(e.remoteAckTimeout)
	defer timer.Stop()
	select {
	case jobErr := <-waitCh:
		if jobErr != nil {
			return nil, jobErr
		}
		return e.multipartResult(ctx, genID)
	case <-timer.C:
		e.unregisterWaiter(jobID)
		return nil, fmt.Errorf("%w: multipart upload queued as job %s", types.ErrClientTimeout, jobID)
	case <-ctx.Done():
		e.unregisterWaiter(jobID)
		return nil, fmt.Errorf("%w: client cancelled while multipart upload %s remains queued", types.ErrClientTimeout, jobID)
	}
}

func (e *Engine) multipartResult(ctx context.Context, genID string) (*s3gw.ObjectMeta, error) {
	gen, err := e.db.GetGenerationByID(ctx, genID)
	if err != nil {
		return nil, err
	}
	return &s3gw.ObjectMeta{
		Key: gen.Key, Size: gen.SizeBytes, ETag: gen.ETag, SHA256Hex: gen.SHA256Hex,
		ContentType: gen.ContentType, LastModified: time.Unix(gen.UpdatedAt, 0).UTC(),
		Metadata: gen.Metadata, State: gen.State,
	}, nil
}
func (e *Engine) AbortMultipartUpload(ctx context.Context, bucket, key, uploadID string) error {
	b, err := e.db.GetBucketByName(ctx, bucket)
	if err != nil {
		return err
	}
	unlockMPU := e.lockKey("__mpu__", uploadID)
	defer unlockMPU()

	u, err := e.db.GetMultipartUpload(ctx, uploadID)
	if err != nil || u.BucketID != b.ID || u.Key != key {
		return fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	if u.State != "open" {
		return fmt.Errorf("%w: upload is not open and cannot be aborted", types.ErrConflict)
	}
	paths, err := e.db.MarkMultipartAborted(ctx, uploadID)
	if err != nil {
		return err
	}
	for _, p := range paths {
		_ = e.staging.Remove(p)
	}
	return nil
}

// === Helpers ===

func resolveByteRange(size, rangeStart, rangeEnd int64) (start, end int64, err error) {
	if size == 0 {
		if rangeStart >= 0 || rangeEnd >= 0 {
			return 0, 0, fmt.Errorf("%w: range on empty object", types.ErrInvalidInput)
		}
		return 0, 0, nil
	}
	if rangeStart < 0 && rangeEnd < 0 {
		return 0, size - 1, nil
	}
	if rangeStart >= 0 {
		start = rangeStart
		if rangeEnd >= 0 && rangeEnd < size {
			end = rangeEnd
		} else {
			end = size - 1
		}
	} else {
		// Suffix byte range: last rangeEnd bytes.
		start = size - rangeEnd
		if start < 0 {
			start = 0
		}
		end = size - 1
	}
	if start >= size || start < 0 || end < start {
		return 0, 0, fmt.Errorf("%w: invalid range %d-%d for size %d", types.ErrInvalidInput, rangeStart, rangeEnd, size)
	}
	return start, end, nil
}

type leasedReadCloser struct {
	rc      io.Reader
	release func()
}

func (l *leasedReadCloser) Read(p []byte) (int, error) { return l.rc.Read(p) }
func (l *leasedReadCloser) Close() error               { l.release(); return nil }

type rateLimitedReader struct {
	ctx     context.Context
	r       io.Reader
	limitFn func() int64
	counter *atomic.Int64
	start   time.Time
	sent    int64
}

func (r *rateLimitedReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		if r.counter != nil {
			r.counter.Add(int64(n))
		}
		if r.limitFn != nil {
			if bps := r.limitFn(); bps > 0 {
				if r.start.IsZero() {
					r.start = time.Now()
				}
				r.sent += int64(n)
				expected := time.Duration(float64(r.sent) / float64(bps) * float64(time.Second))
				if wait := expected - time.Since(r.start); wait > 5*time.Millisecond {
					select {
					case <-time.After(wait):
					case <-r.ctx.Done():
						return n, r.ctx.Err()
					}
				}
			}
		}
	}
	return n, err
}

// multiFileReader sequentially streams across multiple ordered local part files
// without ever concatenating them into a second full local file.
type multiFileReader struct {
	staging *staging.Store
	paths   []string
	sizes   []int64
	offsets []int64 // cumulative start offset of each file
	total   int64
	pos     int64
	curIdx  int
	curFile *os.File
	curRel  func()
}

func newMultiFileReader(store *staging.Store, parts []catalog.MultipartPartRecord, startOffset int64) (*multiFileReader, error) {
	m := &multiFileReader{
		staging: store,
		paths:   make([]string, len(parts)),
		sizes:   make([]int64, len(parts)),
		offsets: make([]int64, len(parts)),
		curIdx:  -1,
	}
	var off int64
	for i, p := range parts {
		m.paths[i] = p.StagedRelPath
		m.sizes[i] = p.SizeBytes
		m.offsets[i] = off
		off += p.SizeBytes
	}
	m.total = off
	m.pos = startOffset
	return m, nil
}

func (m *multiFileReader) Read(p []byte) (int, error) {
	for {
		if m.pos >= m.total {
			m.closeCurrent()
			return 0, io.EOF
		}
		if m.curFile == nil {
			idx := sort.Search(len(m.offsets), func(i int) bool {
				return m.offsets[i]+m.sizes[i] > m.pos
			})
			if idx >= len(m.paths) {
				return 0, io.EOF
			}
			f, rel, err := m.staging.OpenRead(m.paths[idx])
			if err != nil {
				return 0, err
			}
			seekInFile := m.pos - m.offsets[idx]
			if seekInFile > 0 {
				if _, err := f.Seek(seekInFile, io.SeekStart); err != nil {
					rel()
					return 0, err
				}
			}
			m.curIdx = idx
			m.curFile = f
			m.curRel = rel
		}
		n, err := m.curFile.Read(p)
		if n > 0 {
			m.pos += int64(n)
			return n, nil
		}
		if err == io.EOF {
			m.closeCurrent()
			continue
		}
		return n, err
	}
}

func (m *multiFileReader) closeCurrent() {
	if m.curRel != nil {
		m.curRel()
		m.curRel = nil
		m.curFile = nil
		m.curIdx = -1
	}
}

func (m *multiFileReader) Close() error {
	m.closeCurrent()
	return nil
}
