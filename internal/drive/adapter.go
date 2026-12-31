package drive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"time"
)

const (
	// FolderMIME is the Google Drive folder MIME type.
	FolderMIME = "application/vnd.google-apps.folder"
	// ShortcutMIME is ignored during discovery so we never escape our managed root.
	ShortcutMIME = "application/vnd.google-apps.shortcut"
	// DriveFileScope is the strictly required restricted OAuth scope.
	DriveFileScope = "https://www.googleapis.com/auth/drive.file"
	// ResumableChunkAlign is Google Drive's required chunk alignment (256 KiB).
	ResumableChunkAlign = 256 * 1024
	// DefaultChunkSize is the default resumable upload chunk size (32 MiB, 128 * 256 KiB).
	// Drive confirms each chunk before the next one starts, so small chunks waste time. Live uploads
	// averaged 10.5 MB/s with 8 MiB and 17 MB/s with 32 MiB; larger ones were erratic.
	DefaultChunkSize = 32 * 1024 * 1024
	// ManifestFileName is stored inside the managed root for lossless exact-key recovery.
	ManifestFileName = ".havnbyte-manifest.json"
	// AppPropSchemaVersion identifies the Havnbyte metadata schema in Drive appProperties.
	AppPropSchemaVersion = "1"
)

// File represents a Drive v3 file or folder resource.
type File struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	MimeType       string            `json:"mimeType"`
	Parents        []string          `json:"parents,omitempty"`
	Size           int64             `json:"size,string,omitempty"`
	SHA256Checksum string            `json:"sha256Checksum,omitempty"`
	MD5Checksum    string            `json:"md5Checksum,omitempty"`
	Trashed        bool              `json:"trashed"`
	ModifiedTime   time.Time         `json:"modifiedTime,omitempty"`
	AppProperties  map[string]string `json:"appProperties,omitempty"`
}

// Quota reports Google Drive account storage limits and usage.
type Quota struct {
	Email        string `json:"email"`
	LimitBytes   int64  `json:"limitBytes"` // 0 if unlimited
	UsedBytes    int64  `json:"usedBytes"`
	UsageInDrive int64  `json:"usageInDrive"`
	UsageInTrash int64  `json:"usageInTrash"`
}

// ResumableInit holds parameters to initiate a Drive resumable upload session.
type ResumableInit struct {
	Name          string
	ParentID      string
	MimeType      string
	TotalSize     int64
	AppProperties map[string]string
}

// ChunkResult represents the outcome of uploading a chunk or probing an offset.
type ChunkResult struct {
	Completed bool
	Committed int64 // total bytes durably accepted by Drive so far (0..TotalSize)
	File      *File // non-nil when Completed == true
}

// Change represents a Drive file change event from the changes feed.
type Change struct {
	FileID  string
	Removed bool
	File    *File
}

// Adapter defines the storage contract against Google Drive v3 (real or test double).
// Invariant: No method performs permanent cloud deletion; Delete means MoveToTrash.
type Adapter interface {
	GetQuota(ctx context.Context) (*Quota, error)
	EnsureFolder(ctx context.Context, parentID, name string, appProps map[string]string) (*File, error)
	FindFolder(ctx context.Context, parentID, name string) (*File, error)
	ListChildren(ctx context.Context, parentID string, includeTrashed bool) ([]*File, error)
	ListManagedFiles(ctx context.Context, includeTrashed bool) ([]*File, error)
	GetFile(ctx context.Context, fileID string) (*File, error)

	InitResumableUpload(ctx context.Context, req ResumableInit) (sessionURI string, err error)
	ProbeUploadOffset(ctx context.Context, sessionURI string, totalSize int64) (ChunkResult, error)
	UploadChunk(ctx context.Context, sessionURI string, startOffset int64, body io.Reader, chunkLen, totalSize int64) (ChunkResult, error)

	Download(ctx context.Context, fileID string, rangeStart, rangeEnd int64) (io.ReadCloser, int64, error)
	UpdateAppProperties(ctx context.Context, fileID string, props map[string]string) (*File, error)
	TrashFile(ctx context.Context, fileID string) error
	RestoreFromTrash(ctx context.Context, fileID string) (*File, error)

	GetStartPageToken(ctx context.Context) (string, error)
	ListChanges(ctx context.Context, pageToken string) ([]Change, string, error)
}

// KeyHash returns the short SHA-256 hex digest of a logical object key (safe for Drive appProperties).
func KeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16]) // 32 hex chars
}

// BuildAppProperties creates Drive appProperties bounded within Google's 124-byte
// key+value UTF-8 limit per entry.
func BuildAppProperties(bucketID, objectID, generationID, key, sha256Hex, state string) map[string]string {
	truncate := func(s string, max int) string {
		if len(s) <= max {
			return s
		}
		return s[:max]
	}
	return map[string]string{
		"hb_v":     AppPropSchemaVersion,
		"hb_b":     truncate(bucketID, 64),
		"hb_oid":   truncate(objectID, 64),
		"hb_gen":   truncate(generationID, 64),
		"hb_khash": KeyHash(key),
		"hb_sha":   truncate(sha256Hex, 64),
		"hb_state": truncate(state, 24),
	}
}

// RetryAfterError wraps an error with a provider-specified Retry-After delay.
type RetryAfterError struct {
	Err   error
	Delay time.Duration
}

func (e *RetryAfterError) Error() string { return e.Err.Error() }
func (e *RetryAfterError) Unwrap() error { return e.Err }
