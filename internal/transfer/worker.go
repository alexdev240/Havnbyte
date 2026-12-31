package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/types"
)

// Run launches the durable transfer worker pool and blocks until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 0; i < e.maxConcurrency; i++ {
		workerID := fmt.Sprintf("w-%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.workerLoop(ctx, workerID)
		}()
	}
	wg.Wait()
}

func (e *Engine) workerLoop(ctx context.Context, workerID string) {
	ticker := time.NewTicker(e.pollInterval)
	defer ticker.Stop()

	for {
		for {
			if ctx.Err() != nil {
				return
			}
			job, err := e.db.ClaimNextJob(ctx, workerID, e.nowFn().Unix(), e.leaseSeconds)
			if err != nil || job == nil {
				break
			}
			e.processJob(ctx, job)
		}
		select {
		case <-ctx.Done():
			return
		case <-e.wakeCh:
		case <-ticker.C:
		}
	}
}

func (e *Engine) processJob(ctx context.Context, job *types.TransferJob) {
	connects := e.driveConnects.Load()
	stopLease := e.holdJobLease(ctx, job.ID)
	var err error
	switch job.Kind {
	case "upload":
		err = e.runUploadJob(ctx, job, false)
	case "multipart_upload":
		err = e.runUploadJob(ctx, job, true)
	case "trash_old":
		err = e.runTrashJob(ctx, job)
	default:
		err = fmt.Errorf("%w: unknown job kind %s", types.ErrUnsupported, job.Kind)
	}

	stopLease()

	e.activeRatesMu.Lock()
	delete(e.activeJobRates, job.ID)
	delete(e.activeJobDone, job.ID)
	e.activeRatesMu.Unlock()

	if err == nil {
		_ = e.db.UpdateJobState(ctx, job.ID, types.JobCompleted, job.BytesTotal, 0, "")
		e.db.DeleteResumableSession(ctx, job.ID)
		e.emit("transfer.completed", job)
		e.notifyWaiter(job.ID, nil)
		// Resolve any previous failure incident for this key.
		if resolved, inc, _ := e.db.ResolveIncident(ctx, "transfer:"+job.BucketID+":"+job.ObjectKey); resolved && inc != nil && e.incidentSink != nil {
			e.incidentSink("resolved", inc)
		}
		return
	}

	// Handle auth or quota pause cleanly without burning retry attempts.
	if errors.Is(err, types.ErrDriveAuth) {
		_ = e.db.UpdateJobState(ctx, job.ID, types.JobPausedAuth, job.BytesDone, 0, err.Error())
		// Drive was reconnected during this attempt. That resume may have run before the pause
		// above, and nothing else would wake the job, so queue it again here.
		if e.driveConnects.Load() != connects {
			_ = e.db.RetryJobNow(ctx, job.ID) // Not found means that the resume already queued it.
			e.wake()
			return
		}
		e.recordIncident(ctx, "drive:auth", "auth", "critical", "Google Drive authorization required", err.Error(), job.BucketID, job.ObjectKey)
		e.emit("transfer.paused", map[string]any{"jobId": job.ID, "reason": "auth", "error": err.Error()})
		e.notifyWaiter(job.ID, err)
		return
	}
	if errors.Is(err, types.ErrDriveQuota) {
		_ = e.db.UpdateJobState(ctx, job.ID, types.JobPausedCapacity, job.BytesDone, 0, err.Error())
		e.recordIncident(ctx, "drive:quota", "capacity", "critical", "Google Drive storage quota exceeded", err.Error(), job.BucketID, job.ObjectKey)
		e.emit("transfer.paused", map[string]any{"jobId": job.ID, "reason": "quota", "error": err.Error()})
		e.notifyWaiter(job.ID, err)
		return
	}

	// Retryable failures: exponential backoff with jitter + provider Retry-After hint.
	if job.Attempts < job.MaxAttempts && !errors.Is(err, types.ErrNotFound) {
		delay := backoffDelay(job.Attempts, err)
		nextRetry := e.nowFn().Add(delay).Unix()
		_ = e.db.UpdateJobState(ctx, job.ID, types.JobRetryScheduled, job.BytesDone, nextRetry, err.Error())
		e.emit("transfer.retry", map[string]any{"jobId": job.ID, "nextRetryAt": nextRetry, "error": err.Error()})
		if errors.Is(err, types.ErrChecksumMismatch) {
			e.recordIncident(ctx, "checksum:"+job.BucketID+":"+job.ObjectKey, "integrity", "critical",
				"Checksum verification failed", err.Error(), job.BucketID, job.ObjectKey)
		}
		// Remote-ack waiters receive failure promptly so clients retry safely while job persists.
		e.notifyWaiter(job.ID, err)
		return
	}

	_ = e.db.UpdateJobState(ctx, job.ID, types.JobFailed, job.BytesDone, 0, err.Error())
	e.recordIncident(ctx, "transfer:"+job.BucketID+":"+job.ObjectKey, "transfer", "critical",
		"Backup upload failed", fmt.Sprintf("%s: %v", job.ObjectKey, err), job.BucketID, job.ObjectKey)
	e.emit("transfer.failed", map[string]any{"jobId": job.ID, "error": err.Error()})
	e.notifyWaiter(job.ID, err)
}

// holdJobLease renews the lease until the returned function is called. A slow chunk or a long
// read-back can outlast the lease, and another worker would then start the same job.
func (e *Engine) holdJobLease(ctx context.Context, jobID string) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(time.Duration(e.leaseSeconds) * time.Second / 4)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_ = e.db.ExtendJobLease(ctx, jobID, e.nowFn().Unix(), e.leaseSeconds)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (e *Engine) runTrashJob(ctx context.Context, job *types.TransferJob) error {
	if job.DriveFileID == "" {
		return nil
	}
	drv := e.getDrive()
	if drv == nil {
		return types.ErrDriveAuth
	}
	err := drv.TrashFile(ctx, job.DriveFileID)
	if errors.Is(err, types.ErrNotFound) {
		return nil // Already absent.
	}
	return err
}

func (e *Engine) runUploadJob(ctx context.Context, job *types.TransferJob, isMultipart bool) error {
	drv := e.getDrive()
	if drv == nil {
		return types.ErrDriveAuth
	}
	b, err := e.db.GetBucketByID(ctx, job.BucketID)
	if err != nil {
		return err
	}
	gen, err := e.db.GetGenerationByID(ctx, job.GenerationID)
	if err != nil {
		return err
	}
	// If already deleted while queued, abort without uploading.
	if gen.State == types.GenDeleted || gen.State == types.GenSuperseded {
		return nil
	}

	// Open staged source (either single file or sequential multipart parts).
	var parts []catalog.MultipartPartRecord
	if isMultipart {
		parts, err = e.db.ListMultipartParts(ctx, job.UploadID)
		if err != nil {
			return err
		}
		if len(parts) == 0 {
			return fmt.Errorf("%w: no staged parts for upload %s", types.ErrNotFound, job.UploadID)
		}
	}

	openRange := func(offset int64, length int64) (io.ReadCloser, error) {
		if isMultipart {
			mr, err := newMultiFileReader(e.staging, parts, offset)
			if err != nil {
				return nil, err
			}
			limited := &rateLimitedReader{
				ctx:     ctx,
				r:       io.LimitReader(mr, length),
				limitFn: func() int64 { return e.uploadLimitBps.Load() },
				counter: &e.uploadBytesTotal,
			}
			return &leasedReadCloser{rc: limited, release: func() { _ = mr.Close() }}, nil
		}
		f, rel, err := e.staging.OpenRead(gen.StagedRelPath)
		if err != nil {
			return nil, err
		}
		if offset > 0 {
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				rel()
				return nil, err
			}
		}
		limited := &rateLimitedReader{
			ctx:     ctx,
			r:       io.LimitReader(f, length),
			limitFn: func() int64 { return e.uploadLimitBps.Load() },
			counter: &e.uploadBytesTotal,
		}
		return &leasedReadCloser{rc: limited, release: rel}, nil
	}

	// Ensure readable Google Drive folder path: <Root>/<bucket>/<nested/segments>
	parentID, fileName, err := e.ensureDriveObjectParent(ctx, drv, b, gen.Key)
	if err != nil {
		return err
	}

	totalSize := gen.SizeBytes
	appProps := drive.BuildAppProperties(b.ID, gen.ObjectID, gen.ID, gen.Key, gen.SHA256Hex, "uploading")

	// Attempt to resume persisted session first.
	var sessionURI string
	var offset int64
	if savedURI, savedSHA, savedTotal, _, ok := e.db.LoadResumableSession(ctx, e.kr, job.ID); ok && savedSHA == gen.SHA256Hex && savedTotal == totalSize {
		probe, pErr := drv.ProbeUploadOffset(ctx, savedURI, totalSize)
		if pErr == nil {
			if probe.Completed && probe.File != nil {
				return e.verifyAndPublish(ctx, job.ID, drv, b, gen, probe.File, parentID, isMultipart, job.UploadID, parts)
			}
			sessionURI = savedURI
			offset = probe.Committed
		} else if !errors.Is(pErr, types.ErrSessionExpired) && !errors.Is(pErr, types.ErrNotFound) {
			return pErr
		} else {
			e.db.DeleteResumableSession(ctx, job.ID)
		}
	}

	if sessionURI == "" {
		sessionURI, err = drv.InitResumableUpload(ctx, drive.ResumableInit{
			Name:          fileName,
			ParentID:      parentID,
			MimeType:      gen.ContentType,
			TotalSize:     totalSize,
			AppProperties: appProps,
		})
		if err != nil {
			return err
		}
		_ = e.db.SaveResumableSession(ctx, e.kr, job.ID, sessionURI, gen.SHA256Hex, totalSize, 0)
	}

	// Handle zero-byte object upload.
	if totalSize == 0 {
		res, err := drv.UploadChunk(ctx, sessionURI, 0, strings.NewReader(""), 0, 0)
		if err != nil {
			return err
		}
		if res.File == nil {
			return fmt.Errorf("%w: empty upload did not return Drive file metadata", types.ErrDriveUnavailable)
		}
		return e.verifyAndPublish(ctx, job.ID, drv, b, gen, res.File, parentID, isMultipart, job.UploadID, parts)
	}

	// Stream chunks sequentially to Drive.
	startTime := e.nowFn()
	var completedFile *drive.File
	for offset < totalSize {
		chunkLen := e.chunkSize
		if offset+chunkLen > totalSize {
			chunkLen = totalSize - offset
		}
		rc, err := openRange(offset, chunkLen)
		if err != nil {
			return err
		}
		res, upErr := drv.UploadChunk(ctx, sessionURI, offset, rc, chunkLen, totalSize)
		_ = rc.Close()

		if upErr != nil {
			if errors.Is(upErr, types.ErrSessionExpired) {
				e.db.DeleteResumableSession(ctx, job.ID)
			} else {
				// Probe actual server offset so an ambiguous final response reconciles cleanly without duplicate upload!
				if probe, pErr := drv.ProbeUploadOffset(ctx, sessionURI, totalSize); pErr == nil {
					if probe.Completed && probe.File != nil {
						completedFile = probe.File
						break // Proceed directly to verifyAndPublish instead of failing!
					}
					if probe.Committed > offset {
						offset = probe.Committed
						_ = e.db.SaveResumableSession(ctx, e.kr, job.ID, sessionURI, gen.SHA256Hex, totalSize, offset)
					}
				}
			}
			if completedFile == nil {
				return upErr
			}
			break
		}

		if res.Completed && res.File != nil {
			completedFile = res.File
			offset = totalSize
			break
		}
		if res.Committed > offset {
			offset = res.Committed
		} else {
			offset += chunkLen
		}
		job.BytesDone = offset
		_ = e.db.SaveResumableSession(ctx, e.kr, job.ID, sessionURI, gen.SHA256Hex, totalSize, offset)
		_ = e.db.RenewJobLease(ctx, job.ID, e.nowFn().Unix(), e.leaseSeconds, offset)

		elapsed := e.nowFn().Sub(startTime).Seconds()
		rate := int64(0)
		if elapsed > 0.05 {
			rate = int64(float64(offset) / elapsed)
		}
		e.activeRatesMu.Lock()
		e.activeJobDone[job.ID] = offset
		e.activeJobRates[job.ID] = rate
		e.activeRatesMu.Unlock()
		e.emit("transfer.progress", map[string]any{
			"jobId": job.ID, "bucket": b.Name, "key": gen.Key,
			"bytesDone": offset, "bytesTotal": totalSize, "rateBps": rate,
		})
	}

	if completedFile == nil {
		return fmt.Errorf("%w: Drive upload ended without file metadata", types.ErrDriveUnavailable)
	}
	return e.verifyAndPublish(ctx, job.ID, drv, b, gen, completedFile, parentID, isMultipart, job.UploadID, parts)
}

func (e *Engine) verifyAndPublish(
	ctx context.Context,
	jobID string,
	drv drive.Adapter,
	b *types.Bucket,
	gen *catalog.GenerationRecord,
	remote *drive.File,
	parentID string,
	isMultipart bool,
	uploadID string,
	parts []catalog.MultipartPartRecord,
) error {
	// Size check first.
	if remote.Size != gen.SizeBytes {
		_ = drv.TrashFile(ctx, remote.ID)
		e.db.DeleteResumableSession(ctx, jobID) // Force fresh upload on retry instead of re-probing trashed file.
		return fmt.Errorf("%w: remote size %d != expected %d", types.ErrChecksumMismatch, remote.Size, gen.SizeBytes)
	}

	// Whole-object SHA-256 verification.
	remoteSHA := strings.ToLower(remote.SHA256Checksum)
	if remoteSHA == "" {
		// Provider digest absent: perform streamed read-back verification.
		rc, _, err := drv.Download(ctx, remote.ID, -1, -1)
		if err != nil {
			return err
		}
		h := sha256.New()
		n, copyErr := io.CopyBuffer(h, rc, make([]byte, staging.StreamBufSize))
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if n != gen.SizeBytes {
			_ = drv.TrashFile(ctx, remote.ID)
			e.db.DeleteResumableSession(ctx, jobID)
			return fmt.Errorf("%w: read-back size %d != expected %d", types.ErrChecksumMismatch, n, gen.SizeBytes)
		}
		remoteSHA = hex.EncodeToString(h.Sum(nil))
	}

	if gen.SHA256Hex != "" && remoteSHA != strings.ToLower(gen.SHA256Hex) {
		// Block publication & eviction! Trash corrupt remote copy, reset session, keep local source intact.
		_ = drv.TrashFile(ctx, remote.ID)
		e.db.DeleteResumableSession(ctx, jobID)
		return fmt.Errorf("%w: remote sha256 %s != local %s", types.ErrChecksumMismatch, remoteSHA, gen.SHA256Hex)
	}

	// Update Drive appProperties state marker to verified for fresh-install discovery.
	verifiedProps := drive.BuildAppProperties(b.ID, gen.ObjectID, gen.ID, gen.Key, gen.SHA256Hex, "verified")
	_, _ = drv.UpdateAppProperties(ctx, remote.ID, verifiedProps)

	// Atomically publish verified generation with per-key lock & fencing.
	unlock := e.lockKey(b.ID, gen.Key)
	supersededDriveID, err := e.db.PublishVerifiedGeneration(ctx, gen.ID, remote.ID, parentID, e.nowFn().Unix())
	unlock()
	if err != nil {
		return err
	}

	// Safely trash superseded Drive file AFTER new generation is verified & committed.
	if supersededDriveID != "" {
		_ = e.db.EnqueueTrashJob(ctx, b.ID, gen.Key, supersededDriveID)
	}

	// If multipart upload finished verifying, safely release unleased staged part files
	// and delete multipart_parts BEFORE staged_files to satisfy foreign keys.
	if isMultipart && len(parts) > 0 {
		anyLeased := false
		for _, p := range parts {
			if e.staging.IsLeased(p.StagedRelPath) {
				anyLeased = true
				break
			}
		}
		if !anyLeased {
			if err := e.db.DeleteMultipartPartsAndStaged(ctx, uploadID, parts); err == nil {
				for _, p := range parts {
					_ = e.staging.Remove(p.StagedRelPath)
				}
			}
		}
	}

	// Best-effort recovery manifest update for exact keys/metadata.
	_ = e.SyncRecoveryManifest(ctx)
	e.db.RecordAudit(ctx, "worker", "transfer", "object.verified", "object", gen.Key, "ok", map[string]any{
		"bucket": b.Name, "size": gen.SizeBytes, "sha256": gen.SHA256Hex, "driveFileId": remote.ID,
	})
	return nil
}

// EvictVerifiedCache removes oldest verified, inactive, unleased cache files.
// Invariant: NEVER evicts unverified pending bytes (verified_remote = 0) or actively leased files.
func (e *Engine) EvictVerifiedCache(ctx context.Context, olderThanUnix int64, needBytes int64) (int64, error) {
	if olderThanUnix == 0 {
		olderThanUnix = e.nowFn().Unix()
	}
	candidates, err := e.db.ListEvictableStaged(ctx, olderThanUnix, 200)
	if err != nil {
		return 0, err
	}
	var freed int64
	for _, c := range candidates {
		if e.staging.IsLeased(c.RelPath) {
			continue
		}
		if err := e.staging.Remove(c.RelPath); err != nil {
			continue
		}
		// Clear generation's staged_file_id pointer before deleting record.
		if c.GenerationID != "" {
			_, _ = e.db.SQL().ExecContext(ctx, "UPDATE object_generations SET staged_file_id = NULL WHERE id = ?;", c.GenerationID)
		}
		_ = e.db.DeleteStagedRecord(ctx, c.ID)
		freed += c.SizeBytes
		if needBytes > 0 && freed >= needBytes {
			break
		}
	}
	return freed, nil
}

func (e *Engine) ensureDriveObjectParent(ctx context.Context, drv drive.Adapter, b *types.Bucket, key string) (parentID, fileName string, err error) {
	rootID, err := e.ensureRootFolder(ctx, drv)
	if err != nil {
		return "", "", err
	}
	bucketFolderID := b.DriveFolderID
	if bucketFolderID == "" {
		bf, err := drv.EnsureFolder(ctx, rootID, sanitizeDriveName(b.Name), drive.BuildAppProperties(b.ID, "bucket:"+b.ID, "0", b.Name, "", "bucket"))
		if err != nil {
			return "", "", err
		}
		bucketFolderID = bf.ID
		b.DriveFolderID = bf.ID
		_ = e.db.UpdateBucket(ctx, *b)
	}

	cleaned := strings.TrimPrefix(path.Clean("/"+key), "/")
	if cleaned == "" || cleaned == "." {
		cleaned = "object"
	}
	segs := strings.Split(cleaned, "/")
	parentID = bucketFolderID
	for _, seg := range segs[:len(segs)-1] {
		seg = sanitizeDriveName(seg)
		f, err := drv.EnsureFolder(ctx, parentID, seg, nil)
		if err != nil {
			return "", "", err
		}
		parentID = f.ID
	}
	fileName = sanitizeDriveName(segs[len(segs)-1])
	return parentID, fileName, nil
}

func (e *Engine) ensureRootFolder(ctx context.Context, drv drive.Adapter) (string, error) {
	e.driveMu.Lock()
	defer e.driveMu.Unlock()
	if e.rootFolderID != "" {
		return e.rootFolderID, nil
	}
	var saved string
	_ = e.db.SQL().QueryRowContext(ctx, "SELECT root_folder_id FROM drive_sync_state WHERE id = 1;").Scan(&saved)
	if saved != "" {
		e.rootFolderID = saved
		return saved, nil
	}
	rf, err := drv.EnsureFolder(ctx, "", e.rootFolderName, drive.BuildAppProperties("", "root", "0", e.rootFolderName, "", "root"))
	if err != nil {
		return "", err
	}
	e.rootFolderID = rf.ID
	_, _ = e.db.SQL().ExecContext(ctx, `
		INSERT INTO drive_sync_state (id, root_folder_id, last_sync_at) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET root_folder_id = excluded.root_folder_id, last_sync_at = excluded.last_sync_at;
	`, rf.ID, e.nowFn().Unix())
	return rf.ID, nil
}

func sanitizeDriveName(seg string) string {
	seg = strings.TrimSpace(seg)
	if seg == "" || seg == "." || seg == ".." {
		return "_seg"
	}
	return seg
}

func (e *Engine) recordIncident(ctx context.Context, fp, cat, sev, title, detail, bucketID, objKey string) {
	isNew, inc, err := e.db.UpsertIncident(ctx, fp, cat, sev, title, detail, bucketID, objKey)
	if err == nil && isNew && inc != nil && e.incidentSink != nil {
		e.incidentSink("opened", inc)
	}
}

func backoffDelay(attempt int, err error) time.Duration {
	var ra *drive.RetryAfterError
	if errors.As(err, &ra) && ra.Delay > 0 {
		return ra.Delay
	}
	base := math.Min(float64(time.Minute*5), float64(time.Second*2)*math.Pow(2, float64(attempt-1)))
	jitter := 0.8 + rand.Float64()*0.4
	return time.Duration(base * jitter)
}
