package staging

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/types"
)

const (
	// StreamBufSize bounds per-transfer copy buffers (256 KiB aligns with Drive chunks).
	StreamBufSize = 256 * 1024

	// DefaultReserveBytes leaves headroom on the cache volume for safety.
	DefaultReserveBytes int64 = 2 * 1024 * 1024 * 1024 // 2 GiB
)

// SpaceFunc returns (totalBytes, freeBytes) for a filesystem path.
type SpaceFunc func(path string) (total int64, free int64, err error)

// MountCheckFunc verifies that the cache directory is on an expected mount.
type MountCheckFunc func(path string) error

// Store manages durable, uniquely named local staging/cache files.
// Invariant: client-supplied object keys are NEVER joined to local filesystem paths.
type Store struct {
	root         string
	reserveBytes int64
	maxCache     int64 // optional explicit cap (0 means derive from disk total)
	spaceFn      SpaceFunc
	mountCheckFn MountCheckFunc

	mu       sync.Mutex
	reserved int64 // in-flight bytes reserved by active writers
	leases   map[string]int
}

// Options configures a Store.
type Options struct {
	Root         string
	ReserveBytes int64
	MaxCache     int64
	SpaceFn      SpaceFunc
	MountCheckFn MountCheckFunc
}

// StagedResult describes an immutable staged file flushed to disk.
type StagedResult struct {
	ID        string
	RelPath   string
	FullPath  string
	SizeBytes int64
	SHA256Hex string
	MD5Hex    string
}

// Reservation represents an atomic disk-space reservation held during a write.
type Reservation struct {
	store *Store
	bytes int64
	done  bool
}

// Release frees any remaining reserved bytes. Safe to call multiple times.
func (r *Reservation) Release() {
	if r == nil || r.store == nil {
		return
	}
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	if r.done {
		return
	}
	r.store.reserved -= r.bytes
	if r.store.reserved < 0 {
		r.store.reserved = 0
	}
	r.bytes = 0
	r.done = true
}

// New initializes the staging store after checking mount health and creating subdirectories.
func New(opts Options) (*Store, error) {
	if opts.Root == "" {
		return nil, fmt.Errorf("%w: empty cache root", types.ErrCacheUnavailable)
	}
	absRoot, err := filepath.Abs(opts.Root)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", types.ErrCacheUnavailable, err)
	}
	if opts.MountCheckFn != nil {
		if err := opts.MountCheckFn(absRoot); err != nil {
			return nil, fmt.Errorf("%w: %v", types.ErrCacheUnavailable, err)
		}
	}
	for _, sub := range []string{"objects", "parts", "tmp"} {
		if err := os.MkdirAll(filepath.Join(absRoot, sub), 0o700); err != nil {
			return nil, fmt.Errorf("%w: mkdir %s: %v", types.ErrCacheUnavailable, sub, err)
		}
	}
	// Verify writability with a probe file.
	probe := filepath.Join(absRoot, "tmp", ".write-probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: write probe: %v", types.ErrCacheUnavailable, err)
	}
	_ = f.Close()
	_ = os.Remove(probe)

	reserve := opts.ReserveBytes
	if reserve < 0 {
		reserve = 0
	}
	spaceFn := opts.SpaceFn
	if spaceFn == nil {
		spaceFn = defaultSpaceFunc
	}
	return &Store{
		root:         absRoot,
		reserveBytes: reserve,
		maxCache:     opts.MaxCache,
		spaceFn:      spaceFn,
		mountCheckFn: opts.MountCheckFn,
		leases:       make(map[string]int),
	}, nil
}

// Root returns the absolute root path of the cache store.
func (s *Store) Root() string { return s.root }

// CheckMount runs the configured mount check, failing closed if absent.
func (s *Store) CheckMount() error {
	if s.mountCheckFn != nil {
		if err := s.mountCheckFn(s.root); err != nil {
			return fmt.Errorf("%w: %v", types.ErrCacheUnavailable, err)
		}
	}
	info, err := os.Stat(s.root)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: root missing", types.ErrCacheUnavailable)
	}
	return nil
}

// Stats returns (total, free, reserved, reserveHeadroom) for the cache volume.
func (s *Store) Stats() (total int64, free int64, reserved int64, headroom int64, err error) {
	total, free, err = s.spaceFn(s.root)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if s.maxCache > 0 && s.maxCache < total {
		total = s.maxCache
	}
	s.mu.Lock()
	reserved = s.reserved
	s.mu.Unlock()
	headroom = s.reserveBytes
	return total, free, reserved, headroom, nil
}

// Reserve atomically reserves bytes if (free - reserved - reserveBytes >= bytes).
// For unknown-length streams (bytes <= 0), it checks only that at least 1 byte of
// usable space remains above the reserve headroom.
func (s *Store) Reserve(bytes int64) (*Reservation, error) {
	if err := s.CheckMount(); err != nil {
		return nil, err
	}
	_, free, err := s.spaceFn(s.root)
	if err != nil {
		return nil, fmt.Errorf("%w: statvfs: %v", types.ErrCacheUnavailable, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	need := bytes
	if need < 0 {
		need = 0
	}
	usable := free - s.reserved - s.reserveBytes
	if usable <= 0 || need > usable {
		return nil, fmt.Errorf("%w: need %d bytes, usable %d bytes (reserve %d, in-flight %d)",
			types.ErrInsufficientDisk, need, usable, s.reserveBytes, s.reserved)
	}
	s.reserved += need
	return &Reservation{store: s, bytes: need}, nil
}

// AdjustReservation expands or shrinks an active reservation by delta bytes.
func (s *Store) AdjustReservation(r *Reservation, delta int64) error {
	if r == nil || delta == 0 {
		return nil
	}
	if delta > 0 {
		_, free, err := s.spaceFn(s.root)
		if err != nil {
			return fmt.Errorf("%w: %v", types.ErrCacheUnavailable, err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		usable := free - s.reserved - s.reserveBytes
		if delta > usable {
			return fmt.Errorf("%w: stream grew beyond usable space (need +%d, usable %d)",
				types.ErrInsufficientDisk, delta, usable)
		}
		s.reserved += delta
		r.bytes += delta
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	shrink := -delta
	if shrink > r.bytes {
		shrink = r.bytes
	}
	s.reserved -= shrink
	r.bytes -= shrink
	return nil
}

// WriteStream streams r into a randomly named immutable file under kind ("objects" or "parts"),
// hashing SHA-256 and MD5 incrementally with bounded buffers, and fsyncs both file and directory
// before returning. If expectedSize >= 0 and actual size mismatches, the file is removed.
func (s *Store) WriteStream(kind string, r io.Reader, expectedSize int64, res *Reservation) (*StagedResult, error) {
	if kind != "objects" && kind != "parts" && kind != "tmp" {
		return nil, fmt.Errorf("%w: invalid staging kind %q", types.ErrInvalidInput, kind)
	}
	id, err := crypto.RandomHex(16)
	if err != nil {
		return nil, err
	}
	// Shard into 2-char prefix directory to keep individual directory sizes small.
	prefix := id[:2]
	dir := filepath.Join(s.root, kind, prefix)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	_ = syncDir(filepath.Join(s.root, kind))
	tmpPath := filepath.Join(s.root, "tmp", id+".uploading")
	finalRel := filepath.ToSlash(filepath.Join(kind, prefix, id))
	finalPath := filepath.Join(s.root, kind, prefix, id)

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	sha := sha256.New()
	md := md5.New()
	buf := make([]byte, StreamBufSize)
	var written int64

	// Track incremental reservation growth for unknown-length streams.
	var accounted int64
	if res != nil {
		res.store.mu.Lock()
		accounted = res.bytes
		res.store.mu.Unlock()
	}

	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if expectedSize >= 0 && written+int64(n) > expectedSize {
				cleanup()
				return nil, fmt.Errorf("%w: stream exceeded declared Content-Length %d", types.ErrInvalidInput, expectedSize)
			}
			if res != nil && written+int64(n) > accounted {
				delta := (written + int64(n)) - accounted
				if adjErr := s.AdjustReservation(res, delta); adjErr != nil {
					cleanup()
					return nil, adjErr
				}
				accounted += delta
			}
			if _, wErr := f.Write(chunk); wErr != nil {
				cleanup()
				return nil, wErr
			}
			_, _ = sha.Write(chunk)
			_, _ = md.Write(chunk)
			written += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanup()
			return nil, readErr
		}
	}

	if expectedSize >= 0 && written != expectedSize {
		cleanup()
		return nil, fmt.Errorf("%w: short read: got %d bytes, expected %d", types.ErrInvalidInput, written, expectedSize)
	}

	if err := f.Sync(); err != nil {
		cleanup()
		return nil, fmt.Errorf("staging: fsync file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("staging: close file: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("staging: atomic rename: %w", err)
	}
	// Sync parent directory metadata on POSIX systems.
	_ = syncDir(dir)

	return &StagedResult{
		ID:        id,
		RelPath:   finalRel,
		FullPath:  finalPath,
		SizeBytes: written,
		SHA256Hex: hex.EncodeToString(sha.Sum(nil)),
		MD5Hex:    hex.EncodeToString(md.Sum(nil)),
	}, nil
}

// FullPath resolves a catalog-recorded relative path inside the cache root,
// rejecting any path traversal attempt.
func (s *Store) FullPath(relPath string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(relPath))
	if filepath.IsAbs(cleaned) || cleaned == "." || cleaned == ".." {
		return "", fmt.Errorf("%w: invalid relPath", types.ErrInvalidInput)
	}
	full := filepath.Join(s.root, cleaned)
	rel, err := filepath.Rel(s.root, full)
	if err != nil || len(rel) >= 2 && rel[:2] == ".." {
		return "", fmt.Errorf("%w: path escapes cache root", types.ErrInvalidInput)
	}
	return full, nil
}

// OpenRead acquires a reader lease on relPath and returns an *os.File plus a release func.
// Callers MUST invoke release() when finished reading.
func (s *Store) OpenRead(relPath string) (*os.File, func(), error) {
	full, err := s.FullPath(relPath)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	s.leases[relPath]++
	s.mu.Unlock()

	f, err := os.Open(full)
	if err != nil {
		s.releaseLease(relPath)
		return nil, nil, err
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = f.Close()
			s.releaseLease(relPath)
		})
	}
	return f, release, nil
}

// IsLeased reports whether any active reader currently holds a lease on relPath.
func (s *Store) IsLeased(relPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leases[relPath] > 0
}

// Remove deletes a staged file if it is not currently leased.
// Holds s.mu across the lease check and unlink to close the TOCTOU race with OpenRead.
func (s *Store) Remove(relPath string) error {
	full, err := s.FullPath(relPath)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases[relPath] > 0 {
		return fmt.Errorf("%w: staged file is actively leased", types.ErrConflict)
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// VerifyFile recomputes SHA-256 of a staged file to detect silent local corruption.
func (s *Store) VerifyFile(relPath, expectedSHA256 string) (int64, string, error) {
	f, release, err := s.OpenRead(relPath)
	if err != nil {
		return 0, "", err
	}
	defer release()
	h := sha256.New()
	n, err := io.CopyBuffer(h, f, make([]byte, StreamBufSize))
	if err != nil {
		return 0, "", err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if expectedSHA256 != "" && got != expectedSHA256 {
		return n, got, fmt.Errorf("%w: staged file %s got %s want %s", types.ErrChecksumMismatch, relPath, got, expectedSHA256)
	}
	return n, got, nil
}

func (s *Store) releaseLease(relPath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leases[relPath]--
	if s.leases[relPath] <= 0 {
		delete(s.leases, relPath)
	}
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows rejects Sync() on directory handles.
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
