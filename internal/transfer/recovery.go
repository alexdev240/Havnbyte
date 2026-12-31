package transfer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/types"
)

// RecoveryManifest is written inside the Drive managed root so a fresh install
// can rebuild exact S3 keys, buckets, and metadata even for ambiguous filenames.
type RecoveryManifest struct {
	Version int                     `json:"version"`
	SavedAt int64                   `json:"savedAt"`
	Buckets []ManifestBucket        `json:"buckets"`
	Objects []ManifestObjectPointer `json:"objects"`
}

type ManifestBucket struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	DriveFolderID string        `json:"driveFolderId"`
	AckMode       types.AckMode `json:"ackMode"`
	Region        string        `json:"region"`
}

type ManifestObjectPointer struct {
	ObjectID     string            `json:"objectId"`
	GenerationID string            `json:"generationId"`
	GenNumber    int64             `json:"genNumber"`
	BucketID     string            `json:"bucketId"`
	BucketName   string            `json:"bucketName"`
	Key          string            `json:"key"`
	SizeBytes    int64             `json:"sizeBytes"`
	SHA256Hex    string            `json:"sha256Hex"`
	ETag         string            `json:"etag"`
	ContentType  string            `json:"contentType"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	DriveFileID  string            `json:"driveFileId"`
	UpdatedAt    int64             `json:"updatedAt"`
}

// DiscoveryReport previews or reports the result of rebuilding the catalog from Drive.
type DiscoveryReport struct {
	DryRun          bool     `json:"dryRun"`
	BucketsFound    int      `json:"bucketsFound"`
	ObjectsFound    int      `json:"objectsFound"`
	ObjectsImported int      `json:"objectsImported"`
	ForeignIgnored  int      `json:"foreignIgnored"`
	TrashedSkipped  int      `json:"trashedSkipped"`
	AmbiguousKeys   []string `json:"ambiguousKeys"`
	ManifestUsed    bool     `json:"manifestUsed"`
}

// RetentionPreview summarizes objects/generations eligible for optional trash-based retention.
type RetentionPreview struct {
	BucketID        string   `json:"bucketId"`
	BucketName      string   `json:"bucketName"`
	AffectedCount   int      `json:"affectedCount"`
	ReclaimBytes    int64    `json:"reclaimBytes"`
	SampleKeys      []string `json:"sampleKeys"`
	ProtectedActive int      `json:"protectedActive"`
}

// SyncRecoveryManifest writes a bounded JSON recovery manifest inside the managed Drive root.
func (e *Engine) SyncRecoveryManifest(ctx context.Context) error {
	e.manifestMu.Lock()
	defer e.manifestMu.Unlock()

	drv := e.getDrive()
	if drv == nil {
		return types.ErrDriveAuth
	}
	rootID, err := e.ensureRootFolder(ctx, drv)
	if err != nil {
		return err
	}
	buckets, err := e.db.ListBuckets(ctx)
	if err != nil {
		return err
	}
	m := RecoveryManifest{
		Version: 1,
		SavedAt: e.nowFn().Unix(),
	}
	for _, b := range buckets {
		m.Buckets = append(m.Buckets, ManifestBucket{
			ID: b.ID, Name: b.Name, DriveFolderID: b.DriveFolderID, AckMode: b.AckMode, Region: b.Region,
		})
		objs, err := e.db.ListObjects(ctx, b.ID, "", true)
		if err != nil {
			continue
		}
		for _, o := range objs {
			if o.State != types.GenVerified || o.DriveFileID == "" {
				continue
			}
			m.Objects = append(m.Objects, ManifestObjectPointer{
				ObjectID: o.ObjectID, GenerationID: o.GenerationID, GenNumber: o.GenNumber,
				BucketID: b.ID, BucketName: b.Name, Key: o.Key, SizeBytes: o.SizeBytes,
				SHA256Hex: o.SHA256, ETag: o.ETag, ContentType: o.ContentType,
				Metadata: o.Metadata, DriveFileID: o.DriveFileID, UpdatedAt: o.UpdatedAt,
			})
		}
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return err
	}

	// Find any prior manifest file so we replace and trash it cleanly.
	children, err := drv.ListChildren(ctx, rootID, false)
	if err != nil {
		return err
	}
	var oldIDs []string
	for _, ch := range children {
		if ch.Name == drive.ManifestFileName && ch.AppProperties["hb_state"] == "manifest" {
			oldIDs = append(oldIDs, ch.ID)
		}
	}
	sess, err := drv.InitResumableUpload(ctx, drive.ResumableInit{
		Name:          drive.ManifestFileName,
		ParentID:      rootID,
		MimeType:      "application/json",
		TotalSize:     int64(len(payload)),
		AppProperties: drive.BuildAppProperties("", "manifest", "0", drive.ManifestFileName, "", "manifest"),
	})
	if err != nil {
		return err
	}
	res, err := drv.UploadChunk(ctx, sess, 0, bytes.NewReader(payload), int64(len(payload)), int64(len(payload)))
	if err != nil || !res.Completed {
		return err
	}
	for _, oid := range oldIDs {
		_ = drv.TrashFile(ctx, oid)
	}
	return nil
}

// DiscoverFromDrive rebuilds the local catalog from the managed Drive root and manifest.
// Ignores manually added foreign files and shortcuts. Never deletes anything in Drive.
func (e *Engine) DiscoverFromDrive(ctx context.Context, dryRun bool) (*DiscoveryReport, error) {
	drv := e.getDrive()
	if drv == nil {
		return nil, types.ErrDriveAuth
	}
	report := &DiscoveryReport{DryRun: dryRun}

	// Locate managed root via appProperties (does not rely on existing local DB).
	managed, err := drv.ListManagedFiles(ctx, true)
	if err != nil {
		return nil, err
	}
	var manifestFile *drive.File
	var rootFile *drive.File
	var verifiedFiles []*drive.File
	for _, f := range managed {
		if f.MimeType == drive.ShortcutMIME {
			report.ForeignIgnored++
			continue
		}
		state := f.AppProperties["hb_state"]
		if state == "root" && !f.Trashed {
			rootFile = f
			continue
		}
		if state == "manifest" && !f.Trashed {
			if manifestFile == nil || f.ModifiedTime.After(manifestFile.ModifiedTime) {
				manifestFile = f
			}
			continue
		}
		if f.MimeType == drive.FolderMIME {
			continue
		}
		if f.Trashed {
			report.TrashedSkipped++
			continue
		}
		if state == "verified" {
			verifiedFiles = append(verifiedFiles, f)
		} else {
			report.ForeignIgnored++
		}
	}

	// Walk managed root and bucket subfolders to count (and ignore) foreign manual additions.
	if rootFile != nil {
		children, _ := drv.ListChildren(ctx, rootFile.ID, false)
		for _, ch := range children {
			if ch.MimeType == drive.ShortcutMIME {
				report.ForeignIgnored++
				continue
			}
			if ch.AppProperties["hb_v"] != drive.AppPropSchemaVersion {
				report.ForeignIgnored++
				continue
			}
			if ch.MimeType == drive.FolderMIME && ch.AppProperties["hb_state"] == "bucket" {
				subChildren, _ := drv.ListChildren(ctx, ch.ID, false)
				for _, sc := range subChildren {
					// Havnbyte creates the folders of nested keys without app properties.
					if sc.MimeType == drive.FolderMIME {
						continue
					}
					if sc.MimeType == drive.ShortcutMIME || sc.AppProperties["hb_v"] != drive.AppPropSchemaVersion {
						report.ForeignIgnored++
					}
				}
			}
		}
	}

	var manifest *RecoveryManifest
	if manifestFile != nil {
		rc, _, err := drv.Download(ctx, manifestFile.ID, -1, -1)
		if err == nil {
			raw, rErr := io.ReadAll(io.LimitReader(rc, 64*1024*1024))
			_ = rc.Close()
			if rErr == nil {
				var m RecoveryManifest
				if json.Unmarshal(raw, &m) == nil && m.Version == 1 {
					manifest = &m
					report.ManifestUsed = true
				}
			}
		}
	}

	if manifest == nil {
		return report, nil
	}

	// Index non-trashed verified Drive files by ID so manifest never resurrects missing/trashed files.
	liveByID := make(map[string]*drive.File, len(verifiedFiles))
	for _, f := range verifiedFiles {
		liveByID[f.ID] = f
	}

	// Detect ambiguous duplicate active entries for the same (bucket, key).
	keyCounts := make(map[string]int)
	for _, obj := range manifest.Objects {
		if _, alive := liveByID[obj.DriveFileID]; !alive {
			continue
		}
		keyCounts[obj.BucketName+"\x00"+obj.Key]++
	}
	for bk, cnt := range keyCounts {
		if cnt > 1 {
			parts := strings.SplitN(bk, "\x00", 2)
			report.AmbiguousKeys = append(report.AmbiguousKeys, parts[0]+"/"+parts[1])
		}
	}
	sort.Strings(report.AmbiguousKeys)

	report.BucketsFound = len(manifest.Buckets)
	seenBuckets := make(map[string]string)

	for _, mb := range manifest.Buckets {
		if dryRun {
			seenBuckets[mb.Name] = mb.ID
			continue
		}
		existing, err := e.db.GetBucketByName(ctx, mb.Name)
		if errors.Is(err, types.ErrNotFound) {
			created, cErr := e.db.CreateBucket(ctx, types.Bucket{
				ID: mb.ID, Name: mb.Name, DriveFolderID: mb.DriveFolderID, AckMode: mb.AckMode, Region: mb.Region,
			})
			if cErr != nil {
				return nil, cErr
			}
			seenBuckets[mb.Name] = created.ID
		} else if err == nil {
			seenBuckets[mb.Name] = existing.ID
		}
	}

	for _, obj := range manifest.Objects {
		if _, alive := liveByID[obj.DriveFileID]; !alive {
			continue
		}
		report.ObjectsFound++
		if dryRun {
			continue
		}
		bID := seenBuckets[obj.BucketName]
		if bID == "" {
			continue
		}
		now := e.nowFn().Unix()
		metaJSON := "{}"
		if len(obj.Metadata) > 0 {
			if raw, err := json.Marshal(obj.Metadata); err == nil {
				metaJSON = string(raw)
			}
		}
		// Insert/restore object & verified generation pointer idempotently.
		tx, err := e.db.SQL().BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		var objID string
		err = tx.QueryRowContext(ctx, "SELECT id FROM objects WHERE bucket_id = ? AND key = ?;", bID, obj.Key).Scan(&objID)
		if err != nil {
			objID = obj.ObjectID
			if objID == "" {
				r, _ := crypto.RandomHex(8)
				objID = "obj_" + r
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO objects (id, bucket_id, key, deleted, missing_state, updated_at)
				VALUES (?, ?, ?, 0, 'ok', ?);
			`, objID, bID, obj.Key, now); err != nil {
				_ = tx.Rollback()
				continue
			}
		}
		genID := obj.GenerationID
		if genID == "" {
			r, _ := crypto.RandomHex(8)
			genID = "gen_" + r
		}
		_, _ = tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO object_generations (id, object_id, bucket_id, key, gen_number, state, size_bytes, sha256_hex, etag,
				content_type, metadata_json, drive_file_id, ack_mode, acknowledged_at, verified_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 'verified', ?, ?, ?, ?, ?, ?, 'remote', ?, ?, ?, ?);
		`, genID, objID, bID, obj.Key, obj.GenNumber, obj.SizeBytes, obj.SHA256Hex, obj.ETag,
			obj.ContentType, metaJSON, obj.DriveFileID, obj.UpdatedAt, obj.UpdatedAt, obj.UpdatedAt, now)
		_, _ = tx.ExecContext(ctx, `
			UPDATE objects SET current_generation_id = ?, deleted = 0, missing_state = 'ok', missing_detected_at = NULL, updated_at = ?
			WHERE id = ?;
		`, genID, now, objID)
		if err := tx.Commit(); err == nil {
			report.ObjectsImported++
		}
	}

	if !dryRun && rootFile != nil {
		e.driveMu.Lock()
		e.rootFolderID = rootFile.ID
		e.driveMu.Unlock()
		_, _ = e.db.SQL().ExecContext(ctx, `
			INSERT INTO drive_sync_state (id, root_folder_id, last_sync_at) VALUES (1, ?, ?)
			ON CONFLICT(id) DO UPDATE SET root_folder_id = excluded.root_folder_id, last_sync_at = excluded.last_sync_at;
		`, rootFile.ID, e.nowFn().Unix())
	}

	return report, nil
}

// ReconcileMissingFiles checks verified objects against Drive and flags unexpected
// deletions/trashing as missing without conflating temporary auth or network failures.
func (e *Engine) ReconcileMissingFiles(ctx context.Context) (missingCount int, err error) {
	drv := e.getDrive()
	if drv == nil {
		return 0, types.ErrDriveAuth
	}
	objs, err := e.db.ListObjects(ctx, "", "", true)
	if err != nil {
		return 0, err
	}
	now := e.nowFn().Unix()
	for _, o := range objs {
		if o.State != types.GenVerified || o.DriveFileID == "" {
			continue
		}
		f, fErr := drv.GetFile(ctx, o.DriveFileID)
		if fErr != nil {
			if errors.Is(fErr, types.ErrNotFound) {
				_, _ = e.db.SQL().ExecContext(ctx, `
					UPDATE objects SET missing_state = 'missing', missing_detected_at = COALESCE(missing_detected_at, ?)
					WHERE id = ?;
				`, now, o.ObjectID)
				e.recordIncident(ctx, "missing:"+o.ObjectID, "missing", "warning",
					"Backup file missing from Google Drive",
					fmt.Sprintf("%s/%s (%s) was not found in Drive.", o.BucketName, o.Key, o.DriveFileID),
					o.BucketID, o.Key)
				missingCount++
				continue
			}
			// Auth/rate-limit/network errors MUST NOT flag files as deleted!
			if errors.Is(fErr, types.ErrDriveAuth) || errors.Is(fErr, types.ErrDriveUnavailable) || errors.Is(fErr, types.ErrDriveRateLimit) {
				return missingCount, fErr
			}
			continue
		}
		if f.Trashed {
			_, _ = e.db.SQL().ExecContext(ctx, `
				UPDATE objects SET missing_state = 'trashed', missing_detected_at = COALESCE(missing_detected_at, ?)
				WHERE id = ?;
			`, now, o.ObjectID)
			_, _ = e.db.SQL().ExecContext(ctx, "UPDATE object_generations SET drive_trashed = 1 WHERE id = ?;", o.GenerationID)
			e.recordIncident(ctx, "missing:"+o.ObjectID, "missing", "warning",
				"Backup file moved to Drive trash",
				fmt.Sprintf("%s/%s is in Drive trash and can be restored.", o.BucketName, o.Key),
				o.BucketID, o.Key)
			missingCount++
		} else if o.MissingState != "ok" {
			_, _ = e.db.SQL().ExecContext(ctx, `
				UPDATE objects SET missing_state = 'ok', missing_detected_at = NULL WHERE id = ?;
			`, o.ObjectID)
			_, _ = e.db.SQL().ExecContext(ctx, "UPDATE object_generations SET drive_trashed = 0 WHERE id = ?;", o.GenerationID)
			_, _, _ = e.db.ResolveIncident(ctx, "missing:"+o.ObjectID)
		}
	}
	return missingCount, nil
}

// RestoreMissingFromTrash restores a recoverable trashed Drive file for an object.
func (e *Engine) RestoreMissingFromTrash(ctx context.Context, objectID string) error {
	drv := e.getDrive()
	if drv == nil {
		return types.ErrDriveAuth
	}
	var genID, driveID string
	err := e.db.SQL().QueryRowContext(ctx, `
		SELECT g.id, g.drive_file_id FROM objects o
		JOIN object_generations g ON g.id = o.current_generation_id
		WHERE o.id = ?;
	`, objectID).Scan(&genID, &driveID)
	if err != nil {
		return types.ErrNotFound
	}
	if driveID == "" {
		return types.ErrNotFound
	}
	if _, err := drv.RestoreFromTrash(ctx, driveID); err != nil {
		return err
	}
	_, _ = e.db.SQL().ExecContext(ctx, "UPDATE objects SET missing_state = 'ok', missing_detected_at = NULL WHERE id = ?;", objectID)
	_, _ = e.db.SQL().ExecContext(ctx, "UPDATE object_generations SET drive_trashed = 0 WHERE id = ?;", genID)
	_, _, _ = e.db.ResolveIncident(ctx, "missing:"+objectID)
	return nil
}

// PreviewRetention computes what an optional per-bucket retention rule would move to trash.
// Never touches pending, incomplete, or newly superseded generations.
func (e *Engine) PreviewRetention(ctx context.Context, bucketID string) (*RetentionPreview, error) {
	p, _, err := e.computeRetentionCandidates(ctx, bucketID)
	return p, err
}

// ApplyRetention executes an enabled per-bucket retention rule using Drive trash ONLY.
// Pending, incomplete, and unverified generations are always protected.
func (e *Engine) ApplyRetention(ctx context.Context, bucketID string) (*RetentionPreview, error) {
	p, candidates, err := e.computeRetentionCandidates(ctx, bucketID)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return p, nil
	}
	for _, o := range candidates {
		unlock := e.lockKey(bucketID, o.Key)
		driveIDs, dErr := e.db.MarkObjectDeleted(ctx, bucketID, o.Key)
		unlock()
		if dErr != nil {
			continue
		}
		for _, fid := range driveIDs {
			_ = e.db.EnqueueTrashJob(ctx, bucketID, o.Key, fid)
		}
		e.db.RecordAudit(ctx, "worker", "retention", "object.retention_trash", "object", o.Key, "ok", map[string]any{
			"bucket": p.BucketName, "size": o.SizeBytes, "trashedFiles": len(driveIDs),
		})
	}
	e.wake()
	return p, nil
}

func (e *Engine) computeRetentionCandidates(ctx context.Context, bucketID string) (*RetentionPreview, []types.ObjectSummary, error) {
	b, err := e.db.GetBucketByID(ctx, bucketID)
	if err != nil {
		return nil, nil, err
	}
	p := &RetentionPreview{BucketID: b.ID, BucketName: b.Name}
	objs, err := e.db.ListObjects(ctx, b.ID, "", true)
	if err != nil {
		return nil, nil, err
	}
	if !b.RetentionEnabled || (b.RetentionMaxAgeSeconds <= 0 && b.RetentionMaxVersions <= 0) {
		p.ProtectedActive = len(objs)
		return p, nil, nil
	}

	cutoff := e.nowFn().Unix() - b.RetentionMaxAgeSeconds
	var verified []types.ObjectSummary
	for _, o := range objs {
		if o.State != types.GenVerified {
			p.ProtectedActive++
			continue
		}
		verified = append(verified, o)
	}

	selected := make(map[string]bool)
	var candidates []types.ObjectSummary
	// Age rule.
	if b.RetentionMaxAgeSeconds > 0 {
		for _, o := range verified {
			if o.VerifiedAt != nil && *o.VerifiedAt < cutoff {
				if !selected[o.ObjectID] {
					selected[o.ObjectID] = true
					candidates = append(candidates, o)
				}
			}
		}
	}
	// Max-count rule (keep newest N verified objects in bucket).
	if b.RetentionMaxVersions > 0 && len(verified) > b.RetentionMaxVersions {
		sort.Slice(verified, func(i, j int) bool {
			var ti, tj int64
			if verified[i].VerifiedAt != nil {
				ti = *verified[i].VerifiedAt
			}
			if verified[j].VerifiedAt != nil {
				tj = *verified[j].VerifiedAt
			}
			return ti > tj
		})
		for _, o := range verified[b.RetentionMaxVersions:] {
			if !selected[o.ObjectID] {
				selected[o.ObjectID] = true
				candidates = append(candidates, o)
			}
		}
	}

	p.ProtectedActive = len(objs) - len(candidates)
	for _, o := range candidates {
		p.AffectedCount++
		p.ReclaimBytes += o.SizeBytes
		if len(p.SampleKeys) < 20 {
			p.SampleKeys = append(p.SampleKeys, o.Key)
		}
	}
	return p, candidates, nil
}
