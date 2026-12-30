package mgmt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/types"
)

const exportAAD = "havnbyte-config-export-v1"

// ExportBundle is the plaintext structure encrypted with the user-chosen export password
// (completely separate from the machine-local master key).
type ExportBundle struct {
	Version    int                 `json:"version"`
	ExportedAt int64               `json:"exportedAt"`
	Warning    string              `json:"warning"`
	Settings   map[string]string   `json:"settings"`
	Buckets    []types.Bucket      `json:"buckets"`
	AccessKeys []ExportedAccessKey `json:"accessKeys"`
	Schedules  []json.RawMessage   `json:"schedules,omitempty"`
}

type ExportedAccessKey struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	AccessKeyID  string              `json:"accessKeyId"`
	SecretKey    string              `json:"secretKey"`
	SecretPrefix string              `json:"secretPrefix"`
	RevokedAt    *int64              `json:"revokedAt,omitempty"`
	Grants       []types.BucketGrant `json:"grants"`
}

// ExportConfig creates a password-encrypted configuration archive.
// Pending unuploaded bytes on the cache disk are NOT included.
func ExportConfig(ctx context.Context, db *catalog.DB, kr *crypto.Keyring, password string) ([]byte, error) {
	if len(password) < 8 {
		return nil, fmt.Errorf("%w: export password must be at least 8 characters", types.ErrInvalidInput)
	}
	bundle := ExportBundle{
		Version:    1,
		ExportedAt: time.Now().Unix(),
		Warning:    "Configuration exports include settings, buckets, credentials, and policies. Unuploaded pending backup bytes on the local cache volume are NOT included.",
		Settings:   make(map[string]string),
	}

	// Copy non-secret settings verbatim; decrypt machine-key-encrypted OAuth/OIDC configs
	// so they survive import onto a fresh machine with a different master.key.
	sRows, err := db.SQL().QueryContext(ctx, "SELECT key, value_json FROM settings;")
	if err != nil {
		return nil, err
	}
	for sRows.Next() {
		var k, v string
		if err := sRows.Scan(&k, &v); err != nil {
			continue
		}
		if k == "google_oauth_enc" || k == "oidc_enc" {
			continue
		}
		bundle.Settings[k] = v
	}
	_ = sRows.Close()

	oauthMgr := NewOAuthManager(db, kr)
	if gCfg, err := oauthMgr.LoadGoogleConfig(ctx); err == nil && (gCfg.ClientID != "" || gCfg.RefreshToken != "") {
		if raw, mErr := json.Marshal(gCfg); mErr == nil {
			bundle.Settings["_google_oauth_plain"] = string(raw)
		}
	}
	if oCfg, err := oauthMgr.LoadOIDCConfig(ctx); err == nil && (oCfg.Issuer != "" || oCfg.ClientID != "") {
		if raw, mErr := json.Marshal(oCfg); mErr == nil {
			bundle.Settings["_oidc_plain"] = string(raw)
		}
	}

	buckets, err := db.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	bundle.Buckets = buckets

	keys, err := db.ListAccessKeys(ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		_, secret, ok := db.LookupAccessKeySecret(ctx, kr, k.AccessKeyID)
		if !ok {
			// Revoked key: preserve metadata without secret.
			secret = ""
		}
		bundle.AccessKeys = append(bundle.AccessKeys, ExportedAccessKey{
			ID: k.ID, Name: k.Name, AccessKeyID: k.AccessKeyID, SecretKey: secret,
			SecretPrefix: k.SecretPrefix, RevokedAt: k.RevokedAt, Grants: k.Grants,
		})
	}

	raw, err := json.Marshal(bundle)
	if err != nil {
		return nil, err
	}
	return crypto.SealWithPassword(password, raw, []byte(exportAAD))
}

// ImportConfig validates the password and archive schema completely BEFORE mutating
// the live SQLite database. Returns a summary of restored items.
func ImportConfig(ctx context.Context, db *catalog.DB, kr *crypto.Keyring, password string, archive []byte) (*ExportBundle, error) {
	if len(password) == 0 || len(archive) == 0 {
		return nil, fmt.Errorf("%w: password and archive required", types.ErrInvalidInput)
	}
	plain, err := crypto.OpenWithPassword(password, archive, []byte(exportAAD))
	if err != nil {
		return nil, errors.New("invalid export password or corrupted archive")
	}
	var bundle ExportBundle
	if err := json.Unmarshal(plain, &bundle); err != nil {
		return nil, fmt.Errorf("invalid export bundle JSON: %w", err)
	}
	if bundle.Version != 1 {
		return nil, fmt.Errorf("unsupported export bundle version %d", bundle.Version)
	}

	// Apply in a single transaction so partial corruption is impossible.
	tx, err := db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().Unix()
	var googlePlain, oidcPlain string
	for k, v := range bundle.Settings {
		if k == "_google_oauth_plain" {
			googlePlain = v
			continue
		}
		if k == "_oidc_plain" {
			oidcPlain = v
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;
		`, k, v, now); err != nil {
			return nil, err
		}
	}

	// Track oldBucketID -> destinationBucketID so grants survive name conflicts across installs.
	bucketIDMap := make(map[string]string, len(bundle.Buckets))
	for _, b := range bundle.Buckets {
		retEn := 0
		if b.RetentionEnabled {
			retEn = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO buckets (id, name, drive_folder_id, ack_mode, quota_bytes, cache_retention_seconds,
				inactivity_seconds, retention_enabled, retention_max_versions, retention_max_age_seconds,
				region, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET
				ack_mode = excluded.ack_mode, quota_bytes = excluded.quota_bytes,
				cache_retention_seconds = excluded.cache_retention_seconds,
				inactivity_seconds = excluded.inactivity_seconds,
				retention_enabled = excluded.retention_enabled,
				retention_max_versions = excluded.retention_max_versions,
				retention_max_age_seconds = excluded.retention_max_age_seconds,
				region = excluded.region, updated_at = excluded.updated_at;
		`, b.ID, b.Name, b.DriveFolderID, string(b.AckMode), b.QuotaBytes, b.CacheRetentionSeconds,
			b.InactivitySeconds, retEn, b.RetentionMaxVersions, b.RetentionMaxAgeSeconds,
			b.Region, now, now); err != nil {
			return nil, err
		}
		var destID string
		if err := tx.QueryRowContext(ctx, "SELECT id FROM buckets WHERE name = ?;", b.Name).Scan(&destID); err != nil {
			return nil, err
		}
		bucketIDMap[b.ID] = destID
	}

	for _, k := range bundle.AccessKeys {
		if k.SecretKey == "" {
			continue
		}
		enc, err := kr.Seal([]byte(k.SecretKey), []byte("access_key:"+k.ID))
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO access_keys (id, name, access_key_id, secret_key_enc, secret_prefix, revoked_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?);
		`, k.ID, k.Name, k.AccessKeyID, enc, k.SecretPrefix, k.RevokedAt, now); err != nil {
			return nil, err
		}
		for _, g := range k.Grants {
			targetBucketID := bucketIDMap[g.BucketID]
			if targetBucketID == "" {
				targetBucketID = g.BucketID
			}
			cr, cw, cd := 0, 0, 0
			if g.CanRead {
				cr = 1
			}
			if g.CanWrite {
				cw = 1
			}
			if g.CanDelete {
				cd = 1
			}
			_, _ = tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO bucket_grants (access_key_id, bucket_id, can_read, can_write, can_delete)
				VALUES (?, ?, ?, ?, ?);
			`, k.ID, targetBucketID, cr, cw, cd)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// Re-encrypt OAuth/OIDC credentials with the destination machine's keyring.
	oauthMgr := NewOAuthManager(db, kr)
	if googlePlain != "" {
		var gCfg GoogleOAuthConfig
		if json.Unmarshal([]byte(googlePlain), &gCfg) == nil {
			_ = oauthMgr.SaveGoogleConfig(ctx, gCfg)
		}
	}
	if oidcPlain != "" {
		var oCfg OIDCConfig
		if json.Unmarshal([]byte(oidcPlain), &oCfg) == nil {
			_ = oauthMgr.SaveOIDCConfig(ctx, oCfg)
		}
	}
	return &bundle, nil
}
