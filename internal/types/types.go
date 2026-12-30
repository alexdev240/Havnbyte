package types

import "errors"

// Common domain errors used across catalog, staging, drive, transfer, s3gw, and mgmt.
var (
	ErrNotFound         = errors.New("not found")
	ErrAlreadyExists    = errors.New("already exists")
	ErrAccessDenied     = errors.New("access denied")
	ErrInsufficientDisk = errors.New("insufficient local disk space")
	ErrQuotaExceeded    = errors.New("bucket or global quota exceeded")
	ErrCacheUnavailable = errors.New("cache mount unavailable")
	ErrAuthRequired     = errors.New("authentication required")
	ErrDriveAuth        = errors.New("drive authorization error")
	ErrDriveRateLimit   = errors.New("drive rate limit exceeded")
	ErrDriveQuota       = errors.New("drive storage quota exceeded")
	ErrDriveUnavailable = errors.New("drive temporarily unavailable")
	ErrChecksumMismatch = errors.New("checksum mismatch")
	ErrSessionExpired   = errors.New("resumable upload session expired")
	ErrConflict         = errors.New("conflict")
	ErrInvalidInput     = errors.New("invalid input")
	ErrUnsupported      = errors.New("unsupported operation")
	ErrClientTimeout    = errors.New("remote verification timed out")
)

type AckMode string

const (
	AckModeRemote AckMode = "remote"
	AckModeLocal  AckMode = "local"
)

type GenerationState string

const (
	GenReceiving  GenerationState = "receiving"
	GenStaged     GenerationState = "staged"
	GenLocalOnly  GenerationState = "local_only"
	GenUploading  GenerationState = "uploading"
	GenVerifying  GenerationState = "verifying"
	GenVerified   GenerationState = "verified"
	GenFailed     GenerationState = "failed"
	GenSuperseded GenerationState = "superseded"
	GenDeleted    GenerationState = "deleted"
)

type JobState string

const (
	JobQueued         JobState = "queued"
	JobUploading      JobState = "uploading"
	JobVerifying      JobState = "verifying"
	JobRetryScheduled JobState = "retry_scheduled"
	JobPausedAuth     JobState = "paused_auth"
	JobPausedCapacity JobState = "paused_capacity"
	JobFailed         JobState = "failed"
	JobCompleted      JobState = "completed"
	JobCancelled      JobState = "cancelled"
)

type Bucket struct {
	ID                     string  `json:"id"`
	Name                   string  `json:"name"`
	DriveFolderID          string  `json:"driveFolderId"`
	AckMode                AckMode `json:"ackMode"`
	QuotaBytes             int64   `json:"quotaBytes"`
	CacheRetentionSeconds  int64   `json:"cacheRetentionSeconds"`
	InactivitySeconds      int64   `json:"inactivitySeconds"`
	RetentionEnabled       bool    `json:"retentionEnabled"`
	RetentionMaxVersions   int     `json:"retentionMaxVersions"`
	RetentionMaxAgeSeconds int64   `json:"retentionMaxAgeSeconds"`
	Region                 string  `json:"region"`
	LastVerifiedBackupAt   *int64  `json:"lastVerifiedBackupAt"`
	CreatedAt              int64   `json:"createdAt"`
	UpdatedAt              int64   `json:"updatedAt"`
	ObjectCount            int64   `json:"objectCount"`
	UsedBytes              int64   `json:"usedBytes"`
	PendingCount           int64   `json:"pendingCount"`
}

type BucketGrant struct {
	BucketID   string `json:"bucketId"`
	BucketName string `json:"bucketName,omitempty"`
	CanRead    bool   `json:"canRead"`
	CanWrite   bool   `json:"canWrite"`
	CanDelete  bool   `json:"canDelete"`
}

type AccessKey struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	AccessKeyID  string        `json:"accessKeyId"`
	SecretPrefix string        `json:"secretPrefix"`
	RevokedAt    *int64        `json:"revokedAt"`
	ExpiresAt    *int64        `json:"expiresAt"`
	LastUsedAt   *int64        `json:"lastUsedAt"`
	CreatedAt    int64         `json:"createdAt"`
	Grants       []BucketGrant `json:"grants"`
}

type ObjectSummary struct {
	ObjectID       string            `json:"objectId"`
	GenerationID   string            `json:"generationId"`
	BucketID       string            `json:"bucketId"`
	BucketName     string            `json:"bucketName"`
	Key            string            `json:"key"`
	SizeBytes      int64             `json:"sizeBytes"`
	ETag           string            `json:"etag"`
	SHA256         string            `json:"sha256"`
	ContentType    string            `json:"contentType"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	State          GenerationState   `json:"state"`
	MissingState   string            `json:"missingState"`
	DriveFileID    string            `json:"driveFileId,omitempty"`
	DriveTrashed   bool              `json:"driveTrashed"`
	CachedLocally  bool              `json:"cachedLocally"`
	AckMode        AckMode           `json:"ackMode"`
	AcknowledgedAt *int64            `json:"acknowledgedAt"`
	VerifiedAt     *int64            `json:"verifiedAt"`
	UpdatedAt      int64             `json:"updatedAt"`
	GenNumber      int64             `json:"genNumber"`
}

type TransferJob struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	BucketID     string   `json:"bucketId"`
	BucketName   string   `json:"bucketName,omitempty"`
	ObjectKey    string   `json:"objectKey"`
	GenerationID string   `json:"generationId,omitempty"`
	UploadID     string   `json:"uploadId,omitempty"`
	DriveFileID  string   `json:"driveFileId,omitempty"`
	State        JobState `json:"state"`
	BytesTotal   int64    `json:"bytesTotal"`
	BytesDone    int64    `json:"bytesDone"`
	RateBps      int64    `json:"rateBps"`
	Attempts     int      `json:"attempts"`
	MaxAttempts  int      `json:"maxAttempts"`
	NextRetryAt  int64    `json:"nextRetryAt"`
	LastError    string   `json:"lastError"`
	StartedAt    *int64   `json:"startedAt"`
	CompletedAt  *int64   `json:"completedAt"`
	CreatedAt    int64    `json:"createdAt"`
	UpdatedAt    int64    `json:"updatedAt"`
}

type Incident struct {
	ID             string  `json:"id"`
	Fingerprint    string  `json:"fingerprint"`
	Category       string  `json:"category"`
	Severity       string  `json:"severity"`
	Title          string  `json:"title"`
	Detail         string  `json:"detail"`
	State          string  `json:"state"`
	Count          int     `json:"count"`
	BucketID       *string `json:"bucketId,omitempty"`
	ObjectKey      *string `json:"objectKey,omitempty"`
	FirstSeenAt    int64   `json:"firstSeenAt"`
	LastSeenAt     int64   `json:"lastSeenAt"`
	ResolvedAt     *int64  `json:"resolvedAt,omitempty"`
	LastNotifiedAt *int64  `json:"lastNotifiedAt,omitempty"`
}

type AuditEvent struct {
	ID         int64  `json:"id"`
	TS         int64  `json:"ts"`
	ActorType  string `json:"actorType"`
	ActorID    string `json:"actorId"`
	Action     string `json:"action"`
	TargetType string `json:"targetType"`
	TargetID   string `json:"targetId"`
	Result     string `json:"result"`
	DetailJSON string `json:"detailJson"`
}

// UIEvent is sent over SSE from the management listener.
type UIEvent struct {
	Type    string `json:"type"`
	TS      int64  `json:"ts"`
	Payload any    `json:"payload"`
}
