-- Initial Havnbyte catalog schema (SQLite WAL, synchronous=FULL).

CREATE TABLE IF NOT EXISTS settings (
    key TEXT PRIMARY KEY,
    value_json TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    oidc_issuer TEXT NOT NULL DEFAULT '',
    oidc_subject TEXT NOT NULL DEFAULT '',
    disabled INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf_token TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    remote_addr TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS claim_tokens (
    id TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at INTEGER,
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS buckets (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    drive_folder_id TEXT NOT NULL DEFAULT '',
    ack_mode TEXT NOT NULL DEFAULT 'remote' CHECK (ack_mode IN ('remote', 'local')),
    quota_bytes INTEGER NOT NULL DEFAULT 0,
    cache_retention_seconds INTEGER NOT NULL DEFAULT 86400,
    inactivity_seconds INTEGER NOT NULL DEFAULT 0,
    retention_enabled INTEGER NOT NULL DEFAULT 0,
    retention_max_versions INTEGER NOT NULL DEFAULT 0,
    retention_max_age_seconds INTEGER NOT NULL DEFAULT 0,
    region TEXT NOT NULL DEFAULT 'us-east-1',
    last_verified_backup_at INTEGER,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS access_keys (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    access_key_id TEXT NOT NULL UNIQUE,
    secret_key_enc BLOB NOT NULL,
    secret_prefix TEXT NOT NULL,
    revoked_at INTEGER,
    rotated_from_id TEXT,
    expires_at INTEGER,
    last_used_at INTEGER,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_access_keys_akid ON access_keys(access_key_id);

CREATE TABLE IF NOT EXISTS bucket_grants (
    access_key_id TEXT NOT NULL REFERENCES access_keys(id) ON DELETE CASCADE,
    bucket_id TEXT NOT NULL REFERENCES buckets(id) ON DELETE CASCADE,
    can_read INTEGER NOT NULL DEFAULT 0,
    can_write INTEGER NOT NULL DEFAULT 0,
    can_delete INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (access_key_id, bucket_id)
);

CREATE TABLE IF NOT EXISTS objects (
    id TEXT PRIMARY KEY,
    bucket_id TEXT NOT NULL REFERENCES buckets(id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    current_generation_id TEXT,
    pending_generation_id TEXT,
    deleted INTEGER NOT NULL DEFAULT 0,
    missing_state TEXT NOT NULL DEFAULT 'ok' CHECK (missing_state IN ('ok', 'missing', 'trashed', 'access_error')),
    missing_detected_at INTEGER,
    updated_at INTEGER NOT NULL,
    UNIQUE (bucket_id, key)
);
CREATE INDEX IF NOT EXISTS idx_objects_bucket_key ON objects(bucket_id, key);
CREATE INDEX IF NOT EXISTS idx_objects_missing ON objects(missing_state) WHERE missing_state != 'ok';

CREATE TABLE IF NOT EXISTS object_generations (
    id TEXT PRIMARY KEY,
    object_id TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
    bucket_id TEXT NOT NULL REFERENCES buckets(id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    gen_number INTEGER NOT NULL,
    state TEXT NOT NULL CHECK (state IN (
        'receiving',
        'staged',
        'local_only',
        'uploading',
        'verifying',
        'verified',
        'failed',
        'superseded',
        'deleted'
    )),
    size_bytes INTEGER NOT NULL DEFAULT 0,
    sha256_hex TEXT NOT NULL DEFAULT '',
    md5_hex TEXT NOT NULL DEFAULT '',
    etag TEXT NOT NULL DEFAULT '',
    content_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    drive_file_id TEXT NOT NULL DEFAULT '',
    drive_parent_id TEXT NOT NULL DEFAULT '',
    drive_trashed INTEGER NOT NULL DEFAULT 0,
    staged_file_id TEXT,
    ack_mode TEXT NOT NULL DEFAULT 'remote',
    acknowledged_at INTEGER,
    verified_at INTEGER,
    superseded_at INTEGER,
    deleted_at INTEGER,
    last_error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (object_id, gen_number)
);
CREATE INDEX IF NOT EXISTS idx_generations_object ON object_generations(object_id, gen_number DESC);
CREATE INDEX IF NOT EXISTS idx_generations_bucket_state ON object_generations(bucket_id, state);
CREATE INDEX IF NOT EXISTS idx_generations_drive_file ON object_generations(drive_file_id) WHERE drive_file_id != '';

CREATE TABLE IF NOT EXISTS staged_files (
    id TEXT PRIMARY KEY,
    rel_path TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('object', 'part', 'temp')),
    bucket_id TEXT,
    generation_id TEXT,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    sha256_hex TEXT NOT NULL DEFAULT '',
    md5_hex TEXT NOT NULL DEFAULT '',
    verified_remote INTEGER NOT NULL DEFAULT 0,
    pinned_count INTEGER NOT NULL DEFAULT 0,
    last_accessed_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_staged_evict ON staged_files(verified_remote, pinned_count, last_accessed_at);

CREATE TABLE IF NOT EXISTS multipart_uploads (
    upload_id TEXT PRIMARY KEY,
    bucket_id TEXT NOT NULL REFERENCES buckets(id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    content_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'completing', 'completed', 'aborted')),
    completed_generation_id TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_multipart_bucket ON multipart_uploads(bucket_id, key);

CREATE TABLE IF NOT EXISTS multipart_parts (
    upload_id TEXT NOT NULL REFERENCES multipart_uploads(upload_id) ON DELETE CASCADE,
    part_number INTEGER NOT NULL,
    staged_file_id TEXT NOT NULL REFERENCES staged_files(id),
    size_bytes INTEGER NOT NULL,
    etag TEXT NOT NULL,
    sha256_hex TEXT NOT NULL,
    md5_hex TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (upload_id, part_number)
);

CREATE TABLE IF NOT EXISTS transfer_jobs (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('upload', 'multipart_upload', 'trash_old', 'restore_trash', 'verify')),
    bucket_id TEXT NOT NULL,
    object_key TEXT NOT NULL,
    generation_id TEXT,
    upload_id TEXT,
    drive_file_id TEXT,
    state TEXT NOT NULL CHECK (state IN (
        'queued',
        'uploading',
        'verifying',
        'retry_scheduled',
        'paused_auth',
        'paused_capacity',
        'failed',
        'completed',
        'cancelled'
    )),
    bytes_total INTEGER NOT NULL DEFAULT 0,
    bytes_done INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 8,
    next_retry_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    lease_owner TEXT NOT NULL DEFAULT '',
    lease_expires_at INTEGER NOT NULL DEFAULT 0,
    started_at INTEGER,
    completed_at INTEGER,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_jobs_state_retry ON transfer_jobs(state, next_retry_at);
CREATE INDEX IF NOT EXISTS idx_jobs_bucket_key ON transfer_jobs(bucket_id, object_key);

CREATE TABLE IF NOT EXISTS resumable_sessions (
    job_id TEXT PRIMARY KEY REFERENCES transfer_jobs(id) ON DELETE CASCADE,
    session_uri_enc BLOB NOT NULL,
    source_sha256 TEXT NOT NULL,
    total_bytes INTEGER NOT NULL,
    committed_offset INTEGER NOT NULL DEFAULT 0,
    expires_at INTEGER,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS audit_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ts INTEGER NOT NULL,
    actor_type TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    action TEXT NOT NULL,
    target_type TEXT NOT NULL,
    target_id TEXT NOT NULL,
    result TEXT NOT NULL,
    detail_json TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_log(ts DESC);

CREATE TABLE IF NOT EXISTS incidents (
    id TEXT PRIMARY KEY,
    fingerprint TEXT NOT NULL UNIQUE,
    category TEXT NOT NULL,
    severity TEXT NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    title TEXT NOT NULL,
    detail TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('open', 'resolved')),
    count INTEGER NOT NULL DEFAULT 1,
    bucket_id TEXT,
    object_key TEXT,
    first_seen_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    resolved_at INTEGER,
    last_notified_at INTEGER
);
CREATE INDEX IF NOT EXISTS idx_incidents_state ON incidents(state, last_seen_at DESC);

CREATE TABLE IF NOT EXISTS usage_samples (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ts INTEGER NOT NULL,
    granularity TEXT NOT NULL CHECK (granularity IN ('minute', 'hour', 'day')),
    upload_bps INTEGER NOT NULL DEFAULT 0,
    download_bps INTEGER NOT NULL DEFAULT 0,
    drive_used_bytes INTEGER NOT NULL DEFAULT 0,
    drive_total_bytes INTEGER NOT NULL DEFAULT 0,
    managed_bytes INTEGER NOT NULL DEFAULT 0,
    cache_used_bytes INTEGER NOT NULL DEFAULT 0,
    cache_total_bytes INTEGER NOT NULL DEFAULT 0,
    verified_backups INTEGER NOT NULL DEFAULT 0,
    pending_jobs INTEGER NOT NULL DEFAULT 0,
    failed_jobs INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_usage_granularity_ts ON usage_samples(granularity, ts DESC);

CREATE TABLE IF NOT EXISTS notification_channels (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('discord', 'smtp')),
    name TEXT NOT NULL,
    config_enc BLOB NOT NULL,
    events_json TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS report_schedules (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 0,
    cadence TEXT NOT NULL CHECK (cadence IN ('daily', 'weekly', 'monthly')),
    timezone TEXT NOT NULL DEFAULT 'UTC',
    send_hour INTEGER NOT NULL DEFAULT 8,
    send_minute INTEGER NOT NULL DEFAULT 0,
    weekday INTEGER NOT NULL DEFAULT 1,
    day_of_month INTEGER NOT NULL DEFAULT 1,
    range_days INTEGER NOT NULL DEFAULT 7,
    sections_json TEXT NOT NULL DEFAULT '[]',
    channel_ids_json TEXT NOT NULL DEFAULT '[]',
    last_sent_at INTEGER,
    next_run_at INTEGER,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS bandwidth_schedules (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    timezone TEXT NOT NULL DEFAULT 'UTC',
    start_hour INTEGER NOT NULL,
    start_minute INTEGER NOT NULL,
    end_hour INTEGER NOT NULL,
    end_minute INTEGER NOT NULL,
    days_mask INTEGER NOT NULL DEFAULT 127,
    upload_limit_bps INTEGER NOT NULL DEFAULT 0,
    download_limit_bps INTEGER NOT NULL DEFAULT 0,
    max_concurrency INTEGER NOT NULL DEFAULT 2,
    priority INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS drive_sync_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    root_folder_id TEXT NOT NULL DEFAULT '',
    page_token TEXT NOT NULL DEFAULT '',
    account_email TEXT NOT NULL DEFAULT '',
    storage_used_bytes INTEGER NOT NULL DEFAULT 0,
    storage_limit_bytes INTEGER NOT NULL DEFAULT 0,
    storage_trash_bytes INTEGER NOT NULL DEFAULT 0,
    last_sync_at INTEGER,
    last_error TEXT NOT NULL DEFAULT ''
);
