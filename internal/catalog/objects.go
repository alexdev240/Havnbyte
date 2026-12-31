package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/types"
)

// StagedFileRecord mirrors a row in staged_files.
type StagedFileRecord struct {
	ID             string
	RelPath        string
	Kind           string
	BucketID       string
	GenerationID   string
	SizeBytes      int64
	SHA256Hex      string
	MD5Hex         string
	VerifiedRemote bool
	PinnedCount    int
	LastAccessedAt int64
	CreatedAt      int64
}

// GenerationRecord mirrors a row in object_generations.
type GenerationRecord struct {
	ID             string
	ObjectID       string
	BucketID       string
	Key            string
	GenNumber      int64
	State          types.GenerationState
	SizeBytes      int64
	SHA256Hex      string
	MD5Hex         string
	ETag           string
	ContentType    string
	Metadata       map[string]string
	DriveFileID    string
	DriveParentID  string
	DriveTrashed   bool
	StagedFileID   string
	StagedRelPath  string
	AckMode        types.AckMode
	AcknowledgedAt *int64
	VerifiedAt     *int64
	SupersededAt   *int64
	DeletedAt      *int64
	LastError      string
	CreatedAt      int64
	UpdatedAt      int64
}

// MultipartPartRecord mirrors a row in multipart_parts joined with staged_files.
type MultipartPartRecord struct {
	UploadID      string
	PartNumber    int
	StagedFileID  string
	StagedRelPath string
	SizeBytes     int64
	ETag          string
	SHA256Hex     string
	MD5Hex        string
	CreatedAt     int64
}

// MultipartUploadRecord mirrors a row in multipart_uploads.
type MultipartUploadRecord struct {
	UploadID              string
	BucketID              string
	Key                   string
	ContentType           string
	Metadata              map[string]string
	State                 string
	CompletedGenerationID string
	CreatedAt             int64
	UpdatedAt             int64
}

// InsertStagedFile records an immutable staged file.
func (d *DB) InsertStagedFile(ctx context.Context, r StagedFileRecord) error {
	now := time.Now().Unix()
	if r.CreatedAt == 0 {
		r.CreatedAt = now
	}
	if r.LastAccessedAt == 0 {
		r.LastAccessedAt = now
	}
	var bID, gID sql.NullString
	if r.BucketID != "" {
		bID = sql.NullString{String: r.BucketID, Valid: true}
	}
	if r.GenerationID != "" {
		gID = sql.NullString{String: r.GenerationID, Valid: true}
	}
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO staged_files (id, rel_path, kind, bucket_id, generation_id, size_bytes, sha256_hex, md5_hex, verified_remote, pinned_count, last_accessed_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, r.ID, r.RelPath, r.Kind, bID, gID, r.SizeBytes, r.SHA256Hex, r.MD5Hex, boolInt(r.VerifiedRemote), r.PinnedCount, r.LastAccessedAt, r.CreatedAt)
	return err
}

// MarkStagedVerifiedRemote marks a staged file eligible for cache eviction once unpinned.
func (d *DB) MarkStagedVerifiedRemote(ctx context.Context, stagedID string) error {
	_, err := d.sql.ExecContext(ctx, "UPDATE staged_files SET verified_remote = 1 WHERE id = ?;", stagedID)
	return err
}

// TouchStagedAccess updates last_accessed_at for LRU cache eviction.
func (d *DB) TouchStagedAccess(ctx context.Context, stagedID string) {
	_, _ = d.sql.ExecContext(ctx, "UPDATE staged_files SET last_accessed_at = ? WHERE id = ?;", time.Now().Unix(), stagedID)
}

// DeleteStagedRecord deletes a staged_files row after its disk file is removed.
func (d *DB) DeleteStagedRecord(ctx context.Context, stagedID string) error {
	_, err := d.sql.ExecContext(ctx, "DELETE FROM staged_files WHERE id = ?;", stagedID)
	return err
}

// ListEvictableStaged returns verified, unpinned staged files ordered oldest-access first.
// Invariant: NEVER returns unverified pending bytes (verified_remote = 0).
func (d *DB) ListEvictableStaged(ctx context.Context, olderThanUnix int64, limit int) ([]StagedFileRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.QueryContext(ctx, `
		SELECT id, rel_path, kind, COALESCE(bucket_id,''), COALESCE(generation_id,''),
			size_bytes, sha256_hex, md5_hex, verified_remote, pinned_count, last_accessed_at, created_at
		FROM staged_files
		WHERE verified_remote = 1 AND pinned_count = 0 AND kind = 'object' AND last_accessed_at <= ?
		ORDER BY last_accessed_at ASC
		LIMIT ?;
	`, olderThanUnix, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []StagedFileRecord
	for rows.Next() {
		var r StagedFileRecord
		var vr int
		if err := rows.Scan(&r.ID, &r.RelPath, &r.Kind, &r.BucketID, &r.GenerationID,
			&r.SizeBytes, &r.SHA256Hex, &r.MD5Hex, &vr, &r.PinnedCount, &r.LastAccessedAt, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.VerifiedRemote = vr != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// SumStagedBytes returns (totalStagedBytes, pendingUnverifiedBytes).
func (d *DB) SumStagedBytes(ctx context.Context) (int64, int64, error) {
	var total, pending int64
	err := d.sql.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(size_bytes), 0),
			COALESCE(SUM(CASE WHEN verified_remote = 0 THEN size_bytes ELSE 0 END), 0)
		FROM staged_files;
	`).Scan(&total, &pending)
	return total, pending, err
}

// CreateStagedObjectAndJob atomically creates (or updates) the logical object,
// inserts a new generation + staged file row + upload transfer job.
// If ackMode == local, the generation is immediately marked local_only and set as
// current_generation_id so readers see it immediately while the background worker uploads.
// If ackMode == remote, the previous current_generation_id stays untouched until verification commits.
func (d *DB) CreateStagedObjectAndJob(
	ctx context.Context,
	bucketID, key string,
	staged StagedFileRecord,
	etag, contentType string,
	metadata map[string]string,
	ackMode types.AckMode,
) (*GenerationRecord, *types.TransferJob, error) {
	now := time.Now().Unix()
	metaJSON := "{}"
	if len(metadata) > 0 {
		if raw, err := json.Marshal(metadata); err == nil {
			metaJSON = string(raw)
		}
	}

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Find or create logical object row.
	var objID string
	err = tx.QueryRowContext(ctx, "SELECT id FROM objects WHERE bucket_id = ? AND key = ?;", bucketID, key).Scan(&objID)
	if errors.Is(err, sql.ErrNoRows) {
		rid, _ := crypto.RandomHex(8)
		objID = "obj_" + rid
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO objects (id, bucket_id, key, deleted, missing_state, updated_at)
			VALUES (?, ?, ?, 0, 'ok', ?);
		`, objID, bucketID, key, now); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, err
	}

	var maxGen int64
	_ = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(gen_number), 0) FROM object_generations WHERE object_id = ?;", objID).Scan(&maxGen)
	genNum := maxGen + 1
	genRand, _ := crypto.RandomHex(8)
	genID := "gen_" + genRand

	genState := types.GenStaged
	var ackAt sql.NullInt64
	if ackMode == types.AckModeLocal {
		genState = types.GenLocalOnly
		ackAt = sql.NullInt64{Int64: now, Valid: true}
	}

	if staged.ID != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO staged_files (id, rel_path, kind, bucket_id, generation_id, size_bytes, sha256_hex, md5_hex, verified_remote, pinned_count, last_accessed_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?);
		`, staged.ID, staged.RelPath, staged.Kind, bucketID, genID, staged.SizeBytes, staged.SHA256Hex, staged.MD5Hex, now, now); err != nil {
			return nil, nil, err
		}
	}

	var stagedIDPtr sql.NullString
	if staged.ID != "" {
		stagedIDPtr = sql.NullString{String: staged.ID, Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO object_generations (id, object_id, bucket_id, key, gen_number, state, size_bytes, sha256_hex, md5_hex, etag,
			content_type, metadata_json, staged_file_id, ack_mode, acknowledged_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, genID, objID, bucketID, key, genNum, string(genState), staged.SizeBytes, staged.SHA256Hex, staged.MD5Hex, etag,
		contentType, metaJSON, stagedIDPtr, string(ackMode), ackAt, now, now); err != nil {
		return nil, nil, err
	}

	if ackMode == types.AckModeLocal {
		if _, err := tx.ExecContext(ctx, `
			UPDATE objects SET current_generation_id = ?, pending_generation_id = ?, deleted = 0, missing_state = 'ok', missing_detected_at = NULL, updated_at = ?
			WHERE id = ?;
		`, genID, genID, now, objID); err != nil {
			return nil, nil, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE objects SET pending_generation_id = ?, updated_at = ? WHERE id = ?;
		`, genID, now, objID); err != nil {
			return nil, nil, err
		}
	}

	jobRand, _ := crypto.RandomHex(8)
	jobID := "job_" + jobRand
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO transfer_jobs (id, kind, bucket_id, object_key, generation_id, state, bytes_total, bytes_done, attempts, max_attempts, next_retry_at, created_at, updated_at)
		VALUES (?, 'upload', ?, ?, ?, 'queued', ?, 0, 0, 8, 0, ?, ?);
	`, jobID, bucketID, key, genID, staged.SizeBytes, now, now); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}

	gen := &GenerationRecord{
		ID: genID, ObjectID: objID, BucketID: bucketID, Key: key, GenNumber: genNum,
		State: genState, SizeBytes: staged.SizeBytes, SHA256Hex: staged.SHA256Hex, MD5Hex: staged.MD5Hex,
		ETag: etag, ContentType: contentType, Metadata: metadata, StagedFileID: staged.ID, StagedRelPath: staged.RelPath,
		AckMode: ackMode, CreatedAt: now, UpdatedAt: now,
	}
	if ackMode == types.AckModeLocal {
		t := now
		gen.AcknowledgedAt = &t
	}
	job := &types.TransferJob{
		ID: jobID, Kind: "upload", BucketID: bucketID, ObjectKey: key, GenerationID: genID,
		State: types.JobQueued, BytesTotal: staged.SizeBytes, MaxAttempts: 8, CreatedAt: now, UpdatedAt: now,
	}
	return gen, job, nil
}

// CreateMultipartUploadAndJob registers a completed multipart upload generation without
// copying/concatenating parts into a second full local file.
func (d *DB) CreateMultipartGenerationAndJob(
	ctx context.Context,
	bucketID, key, uploadID, contentType string,
	metadata map[string]string,
	totalSize int64,
	etag, sha256Hex string,
	ackMode types.AckMode,
) (*GenerationRecord, *types.TransferJob, error) {
	now := time.Now().Unix()
	metaJSON := "{}"
	if len(metadata) > 0 {
		if raw, err := json.Marshal(metadata); err == nil {
			metaJSON = string(raw)
		}
	}

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var objID string
	err = tx.QueryRowContext(ctx, "SELECT id FROM objects WHERE bucket_id = ? AND key = ?;", bucketID, key).Scan(&objID)
	if errors.Is(err, sql.ErrNoRows) {
		rid, _ := crypto.RandomHex(8)
		objID = "obj_" + rid
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO objects (id, bucket_id, key, deleted, missing_state, updated_at)
			VALUES (?, ?, ?, 0, 'ok', ?);
		`, objID, bucketID, key, now); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, err
	}

	var maxGen int64
	_ = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(gen_number), 0) FROM object_generations WHERE object_id = ?;", objID).Scan(&maxGen)
	genNum := maxGen + 1
	genRand, _ := crypto.RandomHex(8)
	genID := "gen_" + genRand

	genState := types.GenStaged
	var ackAt sql.NullInt64
	if ackMode == types.AckModeLocal {
		genState = types.GenLocalOnly
		ackAt = sql.NullInt64{Int64: now, Valid: true}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO object_generations (id, object_id, bucket_id, key, gen_number, state, size_bytes, sha256_hex, md5_hex, etag,
			content_type, metadata_json, ack_mode, acknowledged_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?);
	`, genID, objID, bucketID, key, genNum, string(genState), totalSize, sha256Hex, etag,
		contentType, metaJSON, string(ackMode), ackAt, now, now); err != nil {
		return nil, nil, err
	}

	if ackMode == types.AckModeLocal {
		if _, err := tx.ExecContext(ctx, `
			UPDATE objects SET current_generation_id = ?, pending_generation_id = ?, deleted = 0, missing_state = 'ok', updated_at = ?
			WHERE id = ?;
		`, genID, genID, now, objID); err != nil {
			return nil, nil, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE objects SET pending_generation_id = ?, updated_at = ? WHERE id = ?;
		`, genID, now, objID); err != nil {
			return nil, nil, err
		}
	}

	jobRand, _ := crypto.RandomHex(8)
	jobID := "job_" + jobRand
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO transfer_jobs (id, kind, bucket_id, object_key, generation_id, upload_id, state, bytes_total, bytes_done, attempts, max_attempts, next_retry_at, created_at, updated_at)
		VALUES (?, 'multipart_upload', ?, ?, ?, ?, 'queued', ?, 0, 0, 8, 0, ?, ?);
	`, jobID, bucketID, key, genID, uploadID, totalSize, now, now); err != nil {
		return nil, nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE multipart_uploads SET state = 'completing', completed_generation_id = ?, updated_at = ? WHERE upload_id = ?;
	`, genID, now, uploadID); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	gen := &GenerationRecord{
		ID: genID, ObjectID: objID, BucketID: bucketID, Key: key, GenNumber: genNum,
		State: genState, SizeBytes: totalSize, SHA256Hex: sha256Hex, ETag: etag,
		ContentType: contentType, Metadata: metadata, AckMode: ackMode, CreatedAt: now, UpdatedAt: now,
	}
	job := &types.TransferJob{
		ID: jobID, Kind: "multipart_upload", BucketID: bucketID, ObjectKey: key, GenerationID: genID,
		UploadID: uploadID, State: types.JobQueued, BytesTotal: totalSize, MaxAttempts: 8, CreatedAt: now, UpdatedAt: now,
	}
	return gen, job, nil
}

// PublishVerifiedGeneration atomically promotes genID to the object's verified current generation,
// marks any previously verified generation superseded, and returns the previous Drive file ID (if any)
// so the caller can enqueue a trash_old job.
// Invariant: Never resurrects a deleted object (if object.deleted == 1 and gen is older than deletion).
func (d *DB) PublishVerifiedGeneration(ctx context.Context, genID, driveFileID, driveParentID string, verifiedAt int64) (supersededDriveID string, err error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	var objID, bucketID, key, stagedID string
	var genNum int64
	if err := tx.QueryRowContext(ctx, `
		SELECT object_id, bucket_id, key, gen_number, COALESCE(staged_file_id,'')
		FROM object_generations WHERE id = ?;
	`, genID).Scan(&objID, &bucketID, &key, &genNum, &stagedID); err != nil {
		return "", err
	}

	var curGenID sql.NullString
	var deleted int
	if err := tx.QueryRowContext(ctx, "SELECT current_generation_id, deleted FROM objects WHERE id = ?;", objID).Scan(&curGenID, &deleted); err != nil {
		return "", err
	}

	// Fencing check: if a newer verified or deleted generation already exists, do NOT overwrite current pointer.
	if curGenID.Valid && curGenID.String != genID {
		var curNum int64
		var curState string
		if err := tx.QueryRowContext(ctx, "SELECT gen_number, state FROM object_generations WHERE id = ?;", curGenID.String).Scan(&curNum, &curState); err == nil {
			if curNum > genNum {
				// Stale worker callback: mark superseded and trash our own newly uploaded Drive file.
				_, _ = tx.ExecContext(ctx, `
					UPDATE object_generations SET state = 'superseded', drive_file_id = ?, drive_parent_id = ?, verified_at = ?, superseded_at = ?, updated_at = ?
					WHERE id = ?;
				`, driveFileID, driveParentID, verifiedAt, verifiedAt, verifiedAt, genID)
				if err := tx.Commit(); err != nil {
					return "", err
				}
				return driveFileID, nil
			}
		}
	}

	// Check if a tombstone (deletion) happened after this generation was created.
	var maxDelNum int64
	_ = tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(gen_number), 0) FROM object_generations WHERE object_id = ? AND state = 'deleted';
	`, objID).Scan(&maxDelNum)
	if deleted == 1 && maxDelNum >= genNum {
		_, _ = tx.ExecContext(ctx, `
			UPDATE object_generations SET state = 'deleted', drive_file_id = ?, drive_parent_id = ?, deleted_at = ?, updated_at = ?
			WHERE id = ?;
		`, driveFileID, driveParentID, verifiedAt, verifiedAt, genID)
		if err := tx.Commit(); err != nil {
			return "", err
		}
		return driveFileID, nil
	}

	// Promote this generation to verified current.
	if _, err := tx.ExecContext(ctx, `
		UPDATE object_generations
		SET state = 'verified', drive_file_id = ?, drive_parent_id = ?, acknowledged_at = COALESCE(acknowledged_at, ?),
			verified_at = ?, last_error = '', updated_at = ?
		WHERE id = ?;
	`, driveFileID, driveParentID, verifiedAt, verifiedAt, verifiedAt, genID); err != nil {
		return "", err
	}

	if stagedID != "" {
		_, _ = tx.ExecContext(ctx, "UPDATE staged_files SET verified_remote = 1 WHERE id = ?;", stagedID)
	}

	// Supersede previous generation and collect its Drive file ID for safe trashing.
	if curGenID.Valid && curGenID.String != genID {
		var prevDriveID string
		_ = tx.QueryRowContext(ctx, "SELECT COALESCE(drive_file_id,'') FROM object_generations WHERE id = ?;", curGenID.String).Scan(&prevDriveID)
		if prevDriveID != "" && prevDriveID != driveFileID {
			supersededDriveID = prevDriveID
		}
		_, _ = tx.ExecContext(ctx, `
			UPDATE object_generations SET state = 'superseded', superseded_at = ?, updated_at = ?
			WHERE id = ? AND state IN ('verified', 'local_only', 'staged');
		`, verifiedAt, verifiedAt, curGenID.String)
	}

	// Update logical object pointer and bucket last verified backup timestamp.
	if _, err := tx.ExecContext(ctx, `
		UPDATE objects SET current_generation_id = ?,
			pending_generation_id = CASE WHEN pending_generation_id = ? THEN NULL ELSE pending_generation_id END,
			deleted = 0, missing_state = 'ok', missing_detected_at = NULL, updated_at = ?
		WHERE id = ?;
	`, genID, genID, verifiedAt, objID); err != nil {
		return "", err
	}
	_, _ = tx.ExecContext(ctx, `
		UPDATE buckets SET last_verified_backup_at = MAX(COALESCE(last_verified_backup_at, 0), ?), updated_at = ?
		WHERE id = ?;
	`, verifiedAt, verifiedAt, bucketID)

	// Mark any superseded multipart upload complete.
	_, _ = tx.ExecContext(ctx, `
		UPDATE multipart_uploads SET state = 'completed', updated_at = ? WHERE completed_generation_id = ?;
	`, verifiedAt, genID)

	if err := tx.Commit(); err != nil {
		return "", err
	}
	return supersededDriveID, nil
}

// GetCurrentGeneration returns the active generation of (bucketID, key).
func (d *DB) GetCurrentGeneration(ctx context.Context, bucketID, key string) (*GenerationRecord, string, error) {
	var g GenerationRecord
	var metaJSON, missingState string
	var ackAt, verAt, supAt, delAt sql.NullInt64
	var stagedID, stagedRel sql.NullString
	var driveTrashed, deleted int
	var ackMode string
	err := d.sql.QueryRowContext(ctx, `
		SELECT g.id, g.object_id, g.bucket_id, g.key, g.gen_number, g.state, g.size_bytes,
			g.sha256_hex, g.md5_hex, g.etag, g.content_type, g.metadata_json,
			g.drive_file_id, g.drive_parent_id, g.drive_trashed, g.staged_file_id, s.rel_path,
			g.ack_mode, g.acknowledged_at, g.verified_at, g.superseded_at, g.deleted_at,
			g.last_error, g.created_at, g.updated_at, o.missing_state, o.deleted
		FROM objects o
		JOIN object_generations g ON g.id = o.current_generation_id
		LEFT JOIN staged_files s ON s.id = g.staged_file_id
		WHERE o.bucket_id = ? AND o.key = ?;
	`, bucketID, key).Scan(
		&g.ID, &g.ObjectID, &g.BucketID, &g.Key, &g.GenNumber, &g.State, &g.SizeBytes,
		&g.SHA256Hex, &g.MD5Hex, &g.ETag, &g.ContentType, &metaJSON,
		&g.DriveFileID, &g.DriveParentID, &driveTrashed, &stagedID, &stagedRel,
		&ackMode, &ackAt, &verAt, &supAt, &delAt,
		&g.LastError, &g.CreatedAt, &g.UpdatedAt, &missingState, &deleted,
	)
	if errors.Is(err, sql.ErrNoRows) || deleted == 1 {
		return nil, "", types.ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	g.DriveTrashed = driveTrashed != 0
	g.AckMode = types.AckMode(ackMode)
	g.StagedFileID = stagedID.String
	g.StagedRelPath = stagedRel.String
	if ackAt.Valid {
		v := ackAt.Int64
		g.AcknowledgedAt = &v
	}
	if verAt.Valid {
		v := verAt.Int64
		g.VerifiedAt = &v
	}
	if supAt.Valid {
		v := supAt.Int64
		g.SupersededAt = &v
	}
	if delAt.Valid {
		v := delAt.Int64
		g.DeletedAt = &v
	}
	if metaJSON != "" {
		_ = json.Unmarshal([]byte(metaJSON), &g.Metadata)
	}
	return &g, missingState, nil
}

// GetGenerationByID returns a specific generation record.
func (d *DB) GetGenerationByID(ctx context.Context, genID string) (*GenerationRecord, error) {
	var g GenerationRecord
	var metaJSON string
	var ackAt, verAt, supAt, delAt sql.NullInt64
	var stagedID, stagedRel sql.NullString
	var driveTrashed int
	var ackMode string
	err := d.sql.QueryRowContext(ctx, `
		SELECT g.id, g.object_id, g.bucket_id, g.key, g.gen_number, g.state, g.size_bytes,
			g.sha256_hex, g.md5_hex, g.etag, g.content_type, g.metadata_json,
			g.drive_file_id, g.drive_parent_id, g.drive_trashed, g.staged_file_id, s.rel_path,
			g.ack_mode, g.acknowledged_at, g.verified_at, g.superseded_at, g.deleted_at,
			g.last_error, g.created_at, g.updated_at
		FROM object_generations g
		LEFT JOIN staged_files s ON s.id = g.staged_file_id
		WHERE g.id = ?;
	`, genID).Scan(
		&g.ID, &g.ObjectID, &g.BucketID, &g.Key, &g.GenNumber, &g.State, &g.SizeBytes,
		&g.SHA256Hex, &g.MD5Hex, &g.ETag, &g.ContentType, &metaJSON,
		&g.DriveFileID, &g.DriveParentID, &driveTrashed, &stagedID, &stagedRel,
		&ackMode, &ackAt, &verAt, &supAt, &delAt,
		&g.LastError, &g.CreatedAt, &g.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, types.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	g.DriveTrashed = driveTrashed != 0
	g.AckMode = types.AckMode(ackMode)
	g.StagedFileID = stagedID.String
	g.StagedRelPath = stagedRel.String
	if ackAt.Valid {
		v := ackAt.Int64
		g.AcknowledgedAt = &v
	}
	if verAt.Valid {
		v := verAt.Int64
		g.VerifiedAt = &v
	}
	if metaJSON != "" {
		_ = json.Unmarshal([]byte(metaJSON), &g.Metadata)
	}
	return &g, nil
}

// MarkObjectDeleted writes a deletion tombstone, cancels pending upload jobs for the key,
// and returns the Drive file IDs that should be moved to trash.
func (d *DB) MarkObjectDeleted(ctx context.Context, bucketID, key string) (driveIDs []string, err error) {
	now := time.Now().Unix()
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var objID string
	var curGenID sql.NullString
	var deleted int
	err = tx.QueryRowContext(ctx, "SELECT id, current_generation_id, deleted FROM objects WHERE bucket_id = ? AND key = ?;", bucketID, key).Scan(&objID, &curGenID, &deleted)
	if errors.Is(err, sql.ErrNoRows) || deleted == 1 {
		return nil, types.ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	// Collect active Drive file IDs belonging to this object.
	rows, err := tx.QueryContext(ctx, `
		SELECT drive_file_id FROM object_generations
		WHERE object_id = ? AND drive_file_id != '' AND drive_trashed = 0 AND state IN ('verified','local_only','uploading');
	`, objID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var fid string
		if err := rows.Scan(&fid); err == nil && fid != "" {
			driveIDs = append(driveIDs, fid)
		}
	}
	_ = rows.Close()

	// Insert tombstone generation with a strictly higher gen_number to fence stale workers.
	var maxGen int64
	_ = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(gen_number), 0) FROM object_generations WHERE object_id = ?;", objID).Scan(&maxGen)
	genRand, _ := crypto.RandomHex(8)
	tombID := "gen_" + genRand
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO object_generations (id, object_id, bucket_id, key, gen_number, state, deleted_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'deleted', ?, ?, ?);
	`, tombID, objID, bucketID, key, maxGen+1, now, now, now); err != nil {
		return nil, err
	}

	// Mark current and pending generations deleted.
	_, _ = tx.ExecContext(ctx, "UPDATE object_generations SET state = 'deleted', deleted_at = ?, updated_at = ? WHERE object_id = ? AND state != 'deleted';", now, now, objID)
	_, _ = tx.ExecContext(ctx, "UPDATE objects SET deleted = 1, current_generation_id = ?, pending_generation_id = NULL, updated_at = ? WHERE id = ?;", tombID, now, objID)
	_, _ = tx.ExecContext(ctx, `
		UPDATE transfer_jobs SET state = 'cancelled', updated_at = ?
		WHERE bucket_id = ? AND object_key = ? AND kind IN ('upload','multipart_upload') AND state IN ('queued','retry_scheduled','paused_auth','paused_capacity');
	`, now, bucketID, key)

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return driveIDs, nil
}

// ListObjects queries active objects in a bucket (optionally filtered by prefix/search).
func (d *DB) ListObjects(ctx context.Context, bucketID, prefix string, includeMissing bool) ([]types.ObjectSummary, error) {
	q := `
		SELECT o.id, g.id, o.bucket_id, b.name, o.key, g.size_bytes, g.etag, g.sha256_hex, g.content_type,
			g.metadata_json, g.state, o.missing_state, g.drive_file_id, g.drive_trashed,
			CASE WHEN g.staged_file_id IS NOT NULL THEN 1 ELSE 0 END AS cached,
			g.ack_mode, g.acknowledged_at, g.verified_at, o.updated_at, g.gen_number
		FROM objects o
		JOIN buckets b ON b.id = o.bucket_id
		JOIN object_generations g ON g.id = o.current_generation_id
		WHERE o.deleted = 0 AND g.state IN ('verified', 'local_only')`
	var args []any
	if bucketID != "" {
		q += " AND o.bucket_id = ?"
		args = append(args, bucketID)
	}
	if prefix != "" {
		q += " AND o.key LIKE ?"
		args = append(args, escapeLike(prefix)+"%")
		q += " ESCAPE '\\'"
	}
	if !includeMissing {
		q += " AND o.missing_state != 'missing'"
	}
	q += " ORDER BY o.key ASC;"

	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []types.ObjectSummary
	for rows.Next() {
		var s types.ObjectSummary
		var metaJSON, state, ackMode string
		var trashed, cached int
		var ackAt, verAt sql.NullInt64
		if err := rows.Scan(
			&s.ObjectID, &s.GenerationID, &s.BucketID, &s.BucketName, &s.Key,
			&s.SizeBytes, &s.ETag, &s.SHA256, &s.ContentType, &metaJSON,
			&state, &s.MissingState, &s.DriveFileID, &trashed, &cached,
			&ackMode, &ackAt, &verAt, &s.UpdatedAt, &s.GenNumber,
		); err != nil {
			return nil, err
		}
		s.State = types.GenerationState(state)
		s.AckMode = types.AckMode(ackMode)
		s.DriveTrashed = trashed != 0
		s.CachedLocally = cached != 0
		if ackAt.Valid {
			v := ackAt.Int64
			s.AcknowledgedAt = &v
		}
		if verAt.Valid {
			v := verAt.Int64
			s.VerifiedAt = &v
		}
		if metaJSON != "" {
			_ = json.Unmarshal([]byte(metaJSON), &s.Metadata)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Multipart upload catalog methods.
func (d *DB) CreateMultipartUpload(ctx context.Context, bucketID, key, contentType string, metadata map[string]string) (string, error) {
	rid, err := crypto.RandomHex(12)
	if err != nil {
		return "", err
	}
	uploadID := "mpu_" + rid
	metaJSON := "{}"
	if len(metadata) > 0 {
		if raw, err := json.Marshal(metadata); err == nil {
			metaJSON = string(raw)
		}
	}
	now := time.Now().Unix()
	_, err = d.sql.ExecContext(ctx, `
		INSERT INTO multipart_uploads (upload_id, bucket_id, key, content_type, metadata_json, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'open', ?, ?);
	`, uploadID, bucketID, key, contentType, metaJSON, now, now)
	return uploadID, err
}

func (d *DB) GetMultipartUpload(ctx context.Context, uploadID string) (*MultipartUploadRecord, error) {
	var r MultipartUploadRecord
	var metaJSON string
	var comp sql.NullString
	err := d.sql.QueryRowContext(ctx, `
		SELECT upload_id, bucket_id, key, content_type, metadata_json, state, completed_generation_id, created_at, updated_at
		FROM multipart_uploads WHERE upload_id = ?;
	`, uploadID).Scan(&r.UploadID, &r.BucketID, &r.Key, &r.ContentType, &metaJSON, &r.State, &comp, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	r.CompletedGenerationID = comp.String
	if metaJSON != "" {
		_ = json.Unmarshal([]byte(metaJSON), &r.Metadata)
	}
	return &r, nil
}

func (d *DB) UpsertMultipartPart(ctx context.Context, uploadID string, partNum int, staged StagedFileRecord, etag string) (oldRelPath string, err error) {
	now := time.Now().Unix()
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	// If replacing an existing part number, grab old staged file path for cleanup.
	var oldStagedID sql.NullString
	_ = tx.QueryRowContext(ctx, "SELECT staged_file_id FROM multipart_parts WHERE upload_id = ? AND part_number = ?;", uploadID, partNum).Scan(&oldStagedID)
	if oldStagedID.Valid {
		_ = tx.QueryRowContext(ctx, "SELECT rel_path FROM staged_files WHERE id = ?;", oldStagedID.String).Scan(&oldRelPath)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO staged_files (id, rel_path, kind, bucket_id, size_bytes, sha256_hex, md5_hex, verified_remote, pinned_count, last_accessed_at, created_at)
		VALUES (?, ?, 'part', ?, ?, ?, ?, 0, 1, ?, ?);
	`, staged.ID, staged.RelPath, staged.BucketID, staged.SizeBytes, staged.SHA256Hex, staged.MD5Hex, now, now); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO multipart_parts (upload_id, part_number, staged_file_id, size_bytes, etag, sha256_hex, md5_hex, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(upload_id, part_number) DO UPDATE SET
			staged_file_id = excluded.staged_file_id, size_bytes = excluded.size_bytes,
			etag = excluded.etag, sha256_hex = excluded.sha256_hex, md5_hex = excluded.md5_hex, created_at = excluded.created_at;
	`, uploadID, partNum, staged.ID, staged.SizeBytes, etag, staged.SHA256Hex, staged.MD5Hex, now); err != nil {
		return "", err
	}
	if oldStagedID.Valid {
		_, _ = tx.ExecContext(ctx, "DELETE FROM staged_files WHERE id = ?;", oldStagedID.String)
	}
	_, _ = tx.ExecContext(ctx, "UPDATE multipart_uploads SET updated_at = ? WHERE upload_id = ?;", now, uploadID)
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return oldRelPath, nil
}

func (d *DB) ListMultipartParts(ctx context.Context, uploadID string) ([]MultipartPartRecord, error) {
	rows, err := d.sql.QueryContext(ctx, `
		SELECT p.upload_id, p.part_number, p.staged_file_id, s.rel_path, p.size_bytes, p.etag, p.sha256_hex, p.md5_hex, p.created_at
		FROM multipart_parts p
		JOIN staged_files s ON s.id = p.staged_file_id
		WHERE p.upload_id = ?
		ORDER BY p.part_number ASC;
	`, uploadID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MultipartPartRecord
	for rows.Next() {
		var r MultipartPartRecord
		if err := rows.Scan(&r.UploadID, &r.PartNumber, &r.StagedFileID, &r.StagedRelPath, &r.SizeBytes, &r.ETag, &r.SHA256Hex, &r.MD5Hex, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) ListOpenMultipartUploads(ctx context.Context, bucketID, prefix string, maxUploads int) ([]MultipartUploadRecord, bool, error) {
	if maxUploads <= 0 {
		maxUploads = 1000
	}
	q := "SELECT upload_id, bucket_id, key, content_type, metadata_json, state, COALESCE(completed_generation_id,''), created_at, updated_at FROM multipart_uploads WHERE bucket_id = ? AND state = 'open'"
	args := []any{bucketID}
	if prefix != "" {
		q += " AND key LIKE ? ESCAPE '\\'"
		args = append(args, escapeLike(prefix)+"%")
	}
	q += " ORDER BY key ASC LIMIT ?;"
	args = append(args, maxUploads+1)

	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	var out []MultipartUploadRecord
	for rows.Next() {
		var r MultipartUploadRecord
		var metaJSON string
		if err := rows.Scan(&r.UploadID, &r.BucketID, &r.Key, &r.ContentType, &metaJSON, &r.State, &r.CompletedGenerationID, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, false, err
		}
		if metaJSON != "" {
			_ = json.Unmarshal([]byte(metaJSON), &r.Metadata)
		}
		out = append(out, r)
	}
	truncated := len(out) > maxUploads
	if truncated {
		out = out[:maxUploads]
	}
	return out, truncated, rows.Err()
}

// PruneUnselectedMultipartParts deletes uploaded parts that were NOT listed in
// CompleteMultipartUpload's ordered parts list, returning their staged rel paths for disk removal.
func (d *DB) PruneUnselectedMultipartParts(ctx context.Context, uploadID string, keepPartNums map[int]bool) ([]string, error) {
	parts, err := d.ListMultipartParts(ctx, uploadID)
	if err != nil {
		return nil, err
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var dropPaths []string
	for _, p := range parts {
		if keepPartNums[p.PartNumber] {
			continue
		}
		dropPaths = append(dropPaths, p.StagedRelPath)
		if _, err := tx.ExecContext(ctx, "DELETE FROM multipart_parts WHERE upload_id = ? AND part_number = ?;", uploadID, p.PartNumber); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM staged_files WHERE id = ?;", p.StagedFileID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return dropPaths, nil
}

// DeleteMultipartPartsAndStaged deletes multipart_parts rows BEFORE staged_files rows
// so foreign_keys=ON does not silently leak staged_files rows (and inflate pendingBytes).
func (d *DB) DeleteMultipartPartsAndStaged(ctx context.Context, uploadID string, parts []MultipartPartRecord) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, p := range parts {
		if _, err := tx.ExecContext(ctx, "DELETE FROM multipart_parts WHERE upload_id = ? AND part_number = ?;", uploadID, p.PartNumber); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM staged_files WHERE id = ?;", p.StagedFileID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkMultipartAborted aborts an OPEN multipart upload atomically.
// Refuses to abort completing/completed uploads so pending backup bytes cannot be destroyed.
func (d *DB) MarkMultipartAborted(ctx context.Context, uploadID string) ([]string, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, "UPDATE multipart_uploads SET state = 'aborted', updated_at = ? WHERE upload_id = ? AND state = 'open';", time.Now().Unix(), uploadID)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, fmt.Errorf("%w: multipart upload is not open and cannot be aborted", types.ErrConflict)
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT p.part_number, p.staged_file_id, s.rel_path
		FROM multipart_parts p JOIN staged_files s ON s.id = p.staged_file_id
		WHERE p.upload_id = ?;
	`, uploadID)
	if err != nil {
		return nil, err
	}
	type item struct {
		num  int
		sid  string
		path string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.num, &it.sid, &it.path); err == nil {
			items = append(items, it)
		}
	}
	_ = rows.Close()

	var paths []string
	for _, it := range items {
		paths = append(paths, it.path)
		_, _ = tx.ExecContext(ctx, "DELETE FROM multipart_parts WHERE upload_id = ? AND part_number = ?;", uploadID, it.num)
		_, _ = tx.ExecContext(ctx, "DELETE FROM staged_files WHERE id = ?;", it.sid)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return paths, nil
}

// Transfer job & resumable session methods.
func (d *DB) EnqueueTrashJob(ctx context.Context, bucketID, key, driveFileID string) error {
	now := time.Now().Unix()
	rid, _ := crypto.RandomHex(8)
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO transfer_jobs (id, kind, bucket_id, object_key, drive_file_id, state, bytes_total, bytes_done, attempts, max_attempts, next_retry_at, created_at, updated_at)
		VALUES (?, 'trash_old', ?, ?, ?, 'queued', 0, 0, 0, 8, 0, ?, ?);
	`, "job_"+rid, bucketID, key, driveFileID, now, now)
	return err
}

func (d *DB) ListJobs(ctx context.Context, activeOnly bool, limit int) ([]types.TransferJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	q := `
		SELECT j.id, j.kind, j.bucket_id, COALESCE(b.name,''), j.object_key, COALESCE(j.generation_id,''),
			COALESCE(j.upload_id,''), COALESCE(j.drive_file_id,''), j.state, j.bytes_total, j.bytes_done,
			j.attempts, j.max_attempts, j.next_retry_at, j.last_error, j.started_at, j.completed_at, j.created_at, j.updated_at
		FROM transfer_jobs j
		LEFT JOIN buckets b ON b.id = j.bucket_id `
	if activeOnly {
		q += "WHERE j.state IN ('queued','uploading','verifying','retry_scheduled','paused_auth','paused_capacity','failed') "
	}
	q += "ORDER BY j.created_at DESC LIMIT ?;"

	rows, err := d.sql.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []types.TransferJob
	for rows.Next() {
		var j types.TransferJob
		var st string
		var startAt, compAt sql.NullInt64
		if err := rows.Scan(&j.ID, &j.Kind, &j.BucketID, &j.BucketName, &j.ObjectKey, &j.GenerationID,
			&j.UploadID, &j.DriveFileID, &st, &j.BytesTotal, &j.BytesDone,
			&j.Attempts, &j.MaxAttempts, &j.NextRetryAt, &j.LastError, &startAt, &compAt, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		j.State = types.JobState(st)
		if startAt.Valid {
			v := startAt.Int64
			j.StartedAt = &v
		}
		if compAt.Valid {
			v := compAt.Int64
			j.CompletedAt = &v
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (d *DB) GetJob(ctx context.Context, jobID string) (*types.TransferJob, error) {
	var j types.TransferJob
	var st string
	var startAt, compAt sql.NullInt64
	err := d.sql.QueryRowContext(ctx, `
		SELECT id, kind, bucket_id, object_key, COALESCE(generation_id,''), COALESCE(upload_id,''), COALESCE(drive_file_id,''),
			state, bytes_total, bytes_done, attempts, max_attempts, next_retry_at, last_error, started_at, completed_at, created_at, updated_at
		FROM transfer_jobs WHERE id = ?;
	`, jobID).Scan(&j.ID, &j.Kind, &j.BucketID, &j.ObjectKey, &j.GenerationID, &j.UploadID, &j.DriveFileID,
		&st, &j.BytesTotal, &j.BytesDone, &j.Attempts, &j.MaxAttempts, &j.NextRetryAt, &j.LastError, &startAt, &compAt, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, types.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.State = types.JobState(st)
	if startAt.Valid {
		v := startAt.Int64
		j.StartedAt = &v
	}
	if compAt.Valid {
		v := compAt.Int64
		j.CompletedAt = &v
	}
	return &j, nil
}

// ClaimNextJob leases one due queued/retry_scheduled job atomically.
func (d *DB) ClaimNextJob(ctx context.Context, owner string, nowUnix int64, leaseSeconds int64) (*types.TransferJob, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var id string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM transfer_jobs
		WHERE (state IN ('queued','retry_scheduled') AND next_retry_at <= ?)
		   OR (state IN ('uploading','verifying') AND lease_expires_at < ?)
		ORDER BY created_at ASC
		LIMIT 1;
	`, nowUnix, nowUnix).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE transfer_jobs
		SET state = 'uploading', lease_owner = ?, lease_expires_at = ?, attempts = attempts + 1,
			started_at = COALESCE(started_at, ?), updated_at = ?
		WHERE id = ?;
	`, owner, nowUnix+leaseSeconds, nowUnix, nowUnix, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return d.GetJob(ctx, id)
}

// RenewJobLease extends lease_expires_at while a long transfer is actively making progress.
func (d *DB) RenewJobLease(ctx context.Context, jobID string, nowUnix, leaseSeconds, bytesDone int64) error {
	_, err := d.sql.ExecContext(ctx, `
		UPDATE transfer_jobs
		SET lease_expires_at = ?, bytes_done = ?, updated_at = ?
		WHERE id = ? AND state IN ('uploading','verifying');
	`, nowUnix+leaseSeconds, bytesDone, nowUnix, jobID)
	return err
}

// ExtendJobLease keeps a running job reserved without touching its progress.
func (d *DB) ExtendJobLease(ctx context.Context, jobID string, nowUnix, leaseSeconds int64) error {
	_, err := d.sql.ExecContext(ctx, `
		UPDATE transfer_jobs SET lease_expires_at = ? WHERE id = ? AND state IN ('uploading','verifying');
	`, nowUnix+leaseSeconds, jobID)
	return err
}

func (d *DB) UpdateJobState(ctx context.Context, jobID string, state types.JobState, bytesDone int64, nextRetryAt int64, lastErr string) error {
	now := time.Now().Unix()
	var compAt sql.NullInt64
	if state == types.JobCompleted || state == types.JobCancelled || state == types.JobFailed {
		compAt = sql.NullInt64{Int64: now, Valid: true}
	}
	_, err := d.sql.ExecContext(ctx, `
		UPDATE transfer_jobs
		SET state = ?, bytes_done = ?, next_retry_at = ?, last_error = ?, lease_expires_at = 0,
			completed_at = COALESCE(?, completed_at), updated_at = ?
		WHERE id = ? AND state != 'cancelled';
	`, string(state), bytesDone, nextRetryAt, lastErr, compAt, now, jobID)
	return err
}

func (d *DB) RetryJobNow(ctx context.Context, jobID string) error {
	res, err := d.sql.ExecContext(ctx, `
		UPDATE transfer_jobs
		SET state = 'queued', next_retry_at = 0, lease_expires_at = 0, last_error = '', updated_at = ?
		WHERE id = ? AND state IN ('failed','retry_scheduled','paused_auth','paused_capacity');
	`, time.Now().Unix(), jobID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return types.ErrNotFound
	}
	return nil
}

func (d *DB) ResumePausedAuthJobs(ctx context.Context) error {
	_, err := d.sql.ExecContext(ctx, `
		UPDATE transfer_jobs SET state = 'queued', next_retry_at = 0, updated_at = ?
		WHERE state = 'paused_auth';
	`, time.Now().Unix())
	return err
}

// SaveResumableSession persists the encrypted Drive resumable session URI + offset.
func (d *DB) SaveResumableSession(ctx context.Context, kr *crypto.Keyring, jobID, sessionURI, sourceSHA string, totalBytes, committedOffset int64) error {
	enc, err := kr.Seal([]byte(sessionURI), []byte("resumable:"+jobID))
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	_, err = d.sql.ExecContext(ctx, `
		INSERT INTO resumable_sessions (job_id, session_uri_enc, source_sha256, total_bytes, committed_offset, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(job_id) DO UPDATE SET
			session_uri_enc = excluded.session_uri_enc,
			source_sha256 = excluded.source_sha256,
			total_bytes = excluded.total_bytes,
			committed_offset = excluded.committed_offset,
			updated_at = excluded.updated_at;
	`, jobID, enc, sourceSHA, totalBytes, committedOffset, now)
	return err
}

// LoadResumableSession decrypts a persisted Drive resumable session.
func (d *DB) LoadResumableSession(ctx context.Context, kr *crypto.Keyring, jobID string) (sessionURI, sourceSHA string, totalBytes, committedOffset int64, ok bool) {
	var enc []byte
	err := d.sql.QueryRowContext(ctx, `
		SELECT session_uri_enc, source_sha256, total_bytes, committed_offset FROM resumable_sessions WHERE job_id = ?;
	`, jobID).Scan(&enc, &sourceSHA, &totalBytes, &committedOffset)
	if err != nil {
		return "", "", 0, 0, false
	}
	plain, err := kr.Open(enc, []byte("resumable:"+jobID))
	if err != nil {
		return "", "", 0, 0, false
	}
	return string(plain), sourceSHA, totalBytes, committedOffset, true
}

func (d *DB) DeleteResumableSession(ctx context.Context, jobID string) {
	_, _ = d.sql.ExecContext(ctx, "DELETE FROM resumable_sessions WHERE job_id = ?;", jobID)
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
