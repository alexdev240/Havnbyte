package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/types"
)

// CreateBucket inserts a new bucket record.
func (d *DB) CreateBucket(ctx context.Context, b types.Bucket) (*types.Bucket, error) {
	if b.Name == "" {
		return nil, fmt.Errorf("%w: bucket name required", types.ErrInvalidInput)
	}
	if b.ID == "" {
		id, err := crypto.RandomHex(8)
		if err != nil {
			return nil, err
		}
		b.ID = "bkt_" + id
	}
	if b.AckMode == "" {
		b.AckMode = types.AckModeRemote
	}
	if b.Region == "" {
		b.Region = "us-east-1"
	}
	if b.CacheRetentionSeconds == 0 {
		b.CacheRetentionSeconds = 86400
	}
	now := time.Now().Unix()
	b.CreatedAt = now
	b.UpdatedAt = now
	retEnabled := 0
	if b.RetentionEnabled {
		retEnabled = 1
	}
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO buckets (id, name, drive_folder_id, ack_mode, quota_bytes, cache_retention_seconds,
			inactivity_seconds, retention_enabled, retention_max_versions, retention_max_age_seconds,
			region, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, b.ID, b.Name, b.DriveFolderID, string(b.AckMode), b.QuotaBytes, b.CacheRetentionSeconds,
		b.InactivitySeconds, retEnabled, b.RetentionMaxVersions, b.RetentionMaxAgeSeconds,
		b.Region, b.CreatedAt, b.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// GetBucketByName returns a bucket by name along with live usage counts.
func (d *DB) GetBucketByName(ctx context.Context, name string) (*types.Bucket, error) {
	return d.scanBucket(d.sql.QueryRowContext(ctx, bucketSelectSQL+" WHERE b.name = ? GROUP BY b.id;", name))
}

// GetBucketByID returns a bucket by ID along with live usage counts.
func (d *DB) GetBucketByID(ctx context.Context, id string) (*types.Bucket, error) {
	return d.scanBucket(d.sql.QueryRowContext(ctx, bucketSelectSQL+" WHERE b.id = ? GROUP BY b.id;", id))
}

// ListBuckets returns all buckets with aggregated counts.
func (d *DB) ListBuckets(ctx context.Context) ([]types.Bucket, error) {
	rows, err := d.sql.QueryContext(ctx, bucketSelectSQL+" GROUP BY b.id ORDER BY b.name ASC;")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []types.Bucket
	for rows.Next() {
		b, err := d.scanBucketRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// UpdateBucket updates mutable bucket policy fields.
func (d *DB) UpdateBucket(ctx context.Context, b types.Bucket) error {
	now := time.Now().Unix()
	retEnabled := 0
	if b.RetentionEnabled {
		retEnabled = 1
	}
	res, err := d.sql.ExecContext(ctx, `
		UPDATE buckets
		SET ack_mode = ?, quota_bytes = ?, cache_retention_seconds = ?, inactivity_seconds = ?,
			retention_enabled = ?, retention_max_versions = ?, retention_max_age_seconds = ?,
			drive_folder_id = ?, region = ?, updated_at = ?
		WHERE id = ?;
	`, string(b.AckMode), b.QuotaBytes, b.CacheRetentionSeconds, b.InactivitySeconds,
		retEnabled, b.RetentionMaxVersions, b.RetentionMaxAgeSeconds,
		b.DriveFolderID, b.Region, now, b.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return types.ErrNotFound
	}
	return nil
}

// DeleteBucket removes a bucket record (caller must check/confirm object count first).
func (d *DB) DeleteBucket(ctx context.Context, id string) error {
	res, err := d.sql.ExecContext(ctx, "DELETE FROM buckets WHERE id = ?;", id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return types.ErrNotFound
	}
	return nil
}

// MarkBucketVerifiedBackup updates the bucket's last_verified_backup_at timestamp.
func (d *DB) MarkBucketVerifiedBackup(ctx context.Context, bucketID string, ts int64) error {
	_, err := d.sql.ExecContext(ctx, `
		UPDATE buckets SET last_verified_backup_at = MAX(COALESCE(last_verified_backup_at, 0), ?), updated_at = ?
		WHERE id = ?;
	`, ts, ts, bucketID)
	return err
}

const bucketSelectSQL = `
SELECT b.id, b.name, b.drive_folder_id, b.ack_mode, b.quota_bytes, b.cache_retention_seconds,
	b.inactivity_seconds, b.retention_enabled, b.retention_max_versions, b.retention_max_age_seconds,
	b.region, b.last_verified_backup_at, b.created_at, b.updated_at,
	COALESCE(SUM(CASE WHEN o.deleted = 0 AND o.current_generation_id IS NOT NULL THEN 1 ELSE 0 END), 0) AS obj_count,
	COALESCE(SUM(CASE WHEN o.deleted = 0 AND g.id IS NOT NULL THEN g.size_bytes ELSE 0 END), 0) AS used_bytes,
	COALESCE((SELECT COUNT(*) FROM transfer_jobs j WHERE j.bucket_id = b.id AND j.state IN ('queued','uploading','verifying','retry_scheduled','paused_auth','paused_capacity')), 0) AS pending_count
FROM buckets b
LEFT JOIN objects o ON o.bucket_id = b.id
LEFT JOIN object_generations g ON g.id = o.current_generation_id`

type scanner interface {
	Scan(dest ...any) error
}

func (d *DB) scanBucket(row scanner) (*types.Bucket, error) {
	b, err := d.scanBucketRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, types.ErrNotFound
	}
	return b, err
}

func (d *DB) scanBucketRow(s scanner) (*types.Bucket, error) {
	var b types.Bucket
	var ack string
	var retEn int
	var lastVer sql.NullInt64
	if err := s.Scan(
		&b.ID, &b.Name, &b.DriveFolderID, &ack, &b.QuotaBytes, &b.CacheRetentionSeconds,
		&b.InactivitySeconds, &retEn, &b.RetentionMaxVersions, &b.RetentionMaxAgeSeconds,
		&b.Region, &lastVer, &b.CreatedAt, &b.UpdatedAt,
		&b.ObjectCount, &b.UsedBytes, &b.PendingCount,
	); err != nil {
		return nil, err
	}
	b.AckMode = types.AckMode(ack)
	b.RetentionEnabled = retEn != 0
	if lastVer.Valid {
		v := lastVer.Int64
		b.LastVerifiedBackupAt = &v
	}
	return &b, nil
}

// CreateAccessKey creates a named S3 credential pair encrypted with the machine-local keyring.
// It returns the metadata plus the plaintext secret ONCE for display.
func (d *DB) CreateAccessKey(ctx context.Context, kr *crypto.Keyring, name string, grants []types.BucketGrant, rotatedFromID string) (*types.AccessKey, string, error) {
	if name == "" {
		return nil, "", fmt.Errorf("%w: access key name required", types.ErrInvalidInput)
	}
	idRand, err := crypto.RandomHex(8)
	if err != nil {
		return nil, "", err
	}
	akRand, err := crypto.RandomHex(10)
	if err != nil {
		return nil, "", err
	}
	secret, err := crypto.RandomToken(30)
	if err != nil {
		return nil, "", err
	}
	id := "key_" + idRand
	akid := "HB" + akRand
	enc, err := kr.Seal([]byte(secret), []byte("access_key:"+id))
	if err != nil {
		return nil, "", err
	}
	prefix := secret
	if len(prefix) > 6 {
		prefix = prefix[:6]
	}
	now := time.Now().Unix()
	var rotFrom sql.NullString
	if rotatedFromID != "" {
		rotFrom = sql.NullString{String: rotatedFromID, Valid: true}
	}

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO access_keys (id, name, access_key_id, secret_key_enc, secret_prefix, rotated_from_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?);
	`, id, name, akid, enc, prefix, rotFrom, now); err != nil {
		_ = tx.Rollback()
		return nil, "", err
	}
	for _, g := range grants {
		cr, cw, cd := boolInt(g.CanRead), boolInt(g.CanWrite), boolInt(g.CanDelete)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO bucket_grants (access_key_id, bucket_id, can_read, can_write, can_delete)
			VALUES (?, ?, ?, ?, ?);
		`, id, g.BucketID, cr, cw, cd); err != nil {
			_ = tx.Rollback()
			return nil, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	return &types.AccessKey{
		ID:           id,
		Name:         name,
		AccessKeyID:  akid,
		SecretPrefix: prefix,
		CreatedAt:    now,
		Grants:       grants,
	}, secret, nil
}

// LookupAccessKeySecret returns (internalID, plaintextSecret, ok) for an active, non-revoked access key.
func (d *DB) LookupAccessKeySecret(ctx context.Context, kr *crypto.Keyring, accessKeyID string) (string, string, bool) {
	var id string
	var enc []byte
	var revoked sql.NullInt64
	var expires sql.NullInt64
	err := d.sql.QueryRowContext(ctx, `
		SELECT id, secret_key_enc, revoked_at, expires_at FROM access_keys WHERE access_key_id = ?;
	`, accessKeyID).Scan(&id, &enc, &revoked, &expires)
	if err != nil || revoked.Valid {
		return "", "", false
	}
	if expires.Valid && time.Now().Unix() > expires.Int64 {
		return "", "", false
	}
	plain, err := kr.Open(enc, []byte("access_key:"+id))
	if err != nil {
		return "", "", false
	}
	return id, string(plain), true
}

// TouchAccessKey records last-used timestamp (best effort).
func (d *DB) TouchAccessKey(ctx context.Context, keyID string) {
	_, _ = d.sql.ExecContext(ctx, "UPDATE access_keys SET last_used_at = ? WHERE id = ?;", time.Now().Unix(), keyID)
}

// GetBucketGrant checks whether bucket exists and returns the key's grant on it.
func (d *DB) GetBucketGrant(ctx context.Context, keyID, bucketName string) (canRead, canWrite, canDelete, bucketExists bool, err error) {
	var bucketID string
	if err := d.sql.QueryRowContext(ctx, "SELECT id FROM buckets WHERE name = ?;", bucketName).Scan(&bucketID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, false, false, nil
		}
		return false, false, false, false, err
	}
	var cr, cw, cd int
	err = d.sql.QueryRowContext(ctx, `
		SELECT can_read, can_write, can_delete FROM bucket_grants WHERE access_key_id = ? AND bucket_id = ?;
	`, keyID, bucketID).Scan(&cr, &cw, &cd)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, false, true, nil
	}
	if err != nil {
		return false, false, false, true, err
	}
	return cr != 0, cw != 0, cd != 0, true, nil
}

// ListAccessKeys returns all access keys (never returning secrets) with their bucket grants.
func (d *DB) ListAccessKeys(ctx context.Context) ([]types.AccessKey, error) {
	rows, err := d.sql.QueryContext(ctx, `
		SELECT id, name, access_key_id, secret_prefix, revoked_at, expires_at, last_used_at, created_at
		FROM access_keys ORDER BY created_at DESC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []types.AccessKey
	for rows.Next() {
		var k types.AccessKey
		var rev, exp, last sql.NullInt64
		if err := rows.Scan(&k.ID, &k.Name, &k.AccessKeyID, &k.SecretPrefix, &rev, &exp, &last, &k.CreatedAt); err != nil {
			return nil, err
		}
		if rev.Valid {
			v := rev.Int64
			k.RevokedAt = &v
		}
		if exp.Valid {
			v := exp.Int64
			k.ExpiresAt = &v
		}
		if last.Valid {
			v := last.Int64
			k.LastUsedAt = &v
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range keys {
		gRows, err := d.sql.QueryContext(ctx, `
			SELECT g.bucket_id, b.name, g.can_read, g.can_write, g.can_delete
			FROM bucket_grants g
			JOIN buckets b ON b.id = g.bucket_id
			WHERE g.access_key_id = ?
			ORDER BY b.name ASC;
		`, keys[i].ID)
		if err != nil {
			return nil, err
		}
		for gRows.Next() {
			var g types.BucketGrant
			var cr, cw, cd int
			if err := gRows.Scan(&g.BucketID, &g.BucketName, &cr, &cw, &cd); err != nil {
				_ = gRows.Close()
				return nil, err
			}
			g.CanRead, g.CanWrite, g.CanDelete = cr != 0, cw != 0, cd != 0
			keys[i].Grants = append(keys[i].Grants, g)
		}
		_ = gRows.Close()
	}
	return keys, nil
}

// UpdateAccessKeyGrants replaces the bucket grant matrix for an access key.
func (d *DB) UpdateAccessKeyGrants(ctx context.Context, keyID string, grants []types.BucketGrant) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM bucket_grants WHERE access_key_id = ?;", keyID); err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, g := range grants {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO bucket_grants (access_key_id, bucket_id, can_read, can_write, can_delete)
			VALUES (?, ?, ?, ?, ?);
		`, keyID, g.BucketID, boolInt(g.CanRead), boolInt(g.CanWrite), boolInt(g.CanDelete)); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// RevokeAccessKey immediately revokes an S3 access key.
func (d *DB) RevokeAccessKey(ctx context.Context, keyID string) error {
	res, err := d.sql.ExecContext(ctx, "UPDATE access_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL;", time.Now().Unix(), keyID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return types.ErrNotFound
	}
	return nil
}

// RecordAudit writes a redacted operational audit event.
func (d *DB) RecordAudit(ctx context.Context, actorType, actorID, action, targetType, targetID, result string, detail any) {
	dj := "{}"
	if detail != nil {
		if m, ok := detail.(map[string]any); ok {
			detail = redactAuditMap(m)
		}
		if raw, err := json.Marshal(detail); err == nil {
			dj = string(raw)
		}
	}
	_, _ = d.sql.ExecContext(ctx, `
		INSERT INTO audit_log (ts, actor_type, actor_id, action, target_type, target_id, result, detail_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?);
	`, time.Now().Unix(), actorType, actorID, action, targetType, targetID, result, dj)
}

func redactAuditMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		lk := ""
		for _, r := range k {
			if r >= 'A' && r <= 'Z' {
				lk += string(r + 32)
			} else {
				lk += string(r)
			}
		}
		if containsAny(lk, "secret", "password", "token", "authorization", "sessionuri", "session_uri", "upload_url", "webhook", "credential", "cookie", "csrf", "privatekey", "private_key") {
			out[k] = "[REDACTED]"
			continue
		}
		if nested, ok := v.(map[string]any); ok {
			out[k] = redactAuditMap(nested)
		} else {
			out[k] = v
		}
	}
	return out
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && len(s) >= len(sub) {
			for i := 0; i <= len(s)-len(sub); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
		}
	}
	return false
}

// ListAudit returns recent audit events with optional filtering.
func (d *DB) ListAudit(ctx context.Context, actionFilter string, limit int) ([]types.AuditEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var rows *sql.Rows
	var err error
	if actionFilter != "" {
		rows, err = d.sql.QueryContext(ctx, `
			SELECT id, ts, actor_type, actor_id, action, target_type, target_id, result, detail_json
			FROM audit_log WHERE action LIKE ? ORDER BY ts DESC, id DESC LIMIT ?;
		`, "%"+actionFilter+"%", limit)
	} else {
		rows, err = d.sql.QueryContext(ctx, `
			SELECT id, ts, actor_type, actor_id, action, target_type, target_id, result, detail_json
			FROM audit_log ORDER BY ts DESC, id DESC LIMIT ?;
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []types.AuditEvent
	for rows.Next() {
		var e types.AuditEvent
		if err := rows.Scan(&e.ID, &e.TS, &e.ActorType, &e.ActorID, &e.Action, &e.TargetType, &e.TargetID, &e.Result, &e.DetailJSON); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// UpsertIncident creates or increments a deduplicated incident by fingerprint.
// Returns true if this is a newly opened incident (for notification dedup).
func (d *DB) UpsertIncident(ctx context.Context, fingerprint, category, severity, title, detail, bucketID, objectKey string) (bool, *types.Incident, error) {
	now := time.Now().Unix()
	var existingID, existingState string
	err := d.sql.QueryRowContext(ctx, "SELECT id, state FROM incidents WHERE fingerprint = ?;", fingerprint).Scan(&existingID, &existingState)
	if errors.Is(err, sql.ErrNoRows) {
		rid, _ := crypto.RandomHex(8)
		id := "inc_" + rid
		var bPtr, kPtr sql.NullString
		if bucketID != "" {
			bPtr = sql.NullString{String: bucketID, Valid: true}
		}
		if objectKey != "" {
			kPtr = sql.NullString{String: objectKey, Valid: true}
		}
		if _, err := d.sql.ExecContext(ctx, `
			INSERT INTO incidents (id, fingerprint, category, severity, title, detail, state, count, bucket_id, object_key, first_seen_at, last_seen_at)
			VALUES (?, ?, ?, ?, ?, ?, 'open', 1, ?, ?, ?, ?);
		`, id, fingerprint, category, severity, title, detail, bPtr, kPtr, now, now); err != nil {
			return false, nil, err
		}
		inc, err := d.GetIncidentByFingerprint(ctx, fingerprint)
		return true, inc, err
	}
	if err != nil {
		return false, nil, err
	}
	isReopen := existingState == "resolved"
	if _, err := d.sql.ExecContext(ctx, `
		UPDATE incidents SET state = 'open', severity = ?, title = ?, detail = ?, count = count + 1, last_seen_at = ?, resolved_at = NULL
		WHERE id = ?;
	`, severity, title, detail, now, existingID); err != nil {
		return false, nil, err
	}
	inc, err := d.GetIncidentByFingerprint(ctx, fingerprint)
	return isReopen, inc, err
}

// ResolveIncident marks an open incident resolved. Returns true if it transitioned from open->resolved.
func (d *DB) ResolveIncident(ctx context.Context, fingerprint string) (bool, *types.Incident, error) {
	now := time.Now().Unix()
	res, err := d.sql.ExecContext(ctx, `
		UPDATE incidents SET state = 'resolved', resolved_at = ?, last_seen_at = ?
		WHERE fingerprint = ? AND state = 'open';
	`, now, now, fingerprint)
	if err != nil {
		return false, nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil, nil
	}
	inc, err := d.GetIncidentByFingerprint(ctx, fingerprint)
	return true, inc, err
}

// GetIncidentByFingerprint fetches a single incident.
func (d *DB) GetIncidentByFingerprint(ctx context.Context, fp string) (*types.Incident, error) {
	var inc types.Incident
	var bID, oKey sql.NullString
	var resAt, notAt sql.NullInt64
	err := d.sql.QueryRowContext(ctx, `
		SELECT id, fingerprint, category, severity, title, detail, state, count, bucket_id, object_key,
			first_seen_at, last_seen_at, resolved_at, last_notified_at
		FROM incidents WHERE fingerprint = ?;
	`, fp).Scan(&inc.ID, &inc.Fingerprint, &inc.Category, &inc.Severity, &inc.Title, &inc.Detail,
		&inc.State, &inc.Count, &bID, &oKey, &inc.FirstSeenAt, &inc.LastSeenAt, &resAt, &notAt)
	if err != nil {
		return nil, err
	}
	if bID.Valid {
		v := bID.String
		inc.BucketID = &v
	}
	if oKey.Valid {
		v := oKey.String
		inc.ObjectKey = &v
	}
	if resAt.Valid {
		v := resAt.Int64
		inc.ResolvedAt = &v
	}
	if notAt.Valid {
		v := notAt.Int64
		inc.LastNotifiedAt = &v
	}
	return &inc, nil
}

// ListIncidents returns recent incidents (optionally open only).
func (d *DB) ListIncidents(ctx context.Context, openOnly bool, limit int) ([]types.Incident, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, fingerprint, category, severity, title, detail, state, count, bucket_id, object_key,
		first_seen_at, last_seen_at, resolved_at, last_notified_at FROM incidents `
	if openOnly {
		q += `WHERE state = 'open' `
	}
	q += `ORDER BY last_seen_at DESC LIMIT ?;`
	rows, err := d.sql.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []types.Incident
	for rows.Next() {
		var inc types.Incident
		var bID, oKey sql.NullString
		var resAt, notAt sql.NullInt64
		if err := rows.Scan(&inc.ID, &inc.Fingerprint, &inc.Category, &inc.Severity, &inc.Title, &inc.Detail,
			&inc.State, &inc.Count, &bID, &oKey, &inc.FirstSeenAt, &inc.LastSeenAt, &resAt, &notAt); err != nil {
			return nil, err
		}
		if bID.Valid {
			v := bID.String
			inc.BucketID = &v
		}
		if oKey.Valid {
			v := oKey.String
			inc.ObjectKey = &v
		}
		if resAt.Valid {
			v := resAt.Int64
			inc.ResolvedAt = &v
		}
		if notAt.Valid {
			v := notAt.Int64
			inc.LastNotifiedAt = &v
		}
		out = append(out, inc)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
