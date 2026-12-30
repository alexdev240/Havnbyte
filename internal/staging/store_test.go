package staging

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/alexdev240/havnbyte/internal/types"
)

func TestWriteStreamReserveLeaseAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	fakeFree := int64(10 * 1024 * 1024)
	s, err := New(Options{
		Root:         dir,
		ReserveBytes: 2 * 1024 * 1024,
		SpaceFn: func(string) (int64, int64, error) {
			return 20 * 1024 * 1024, fakeFree, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	payload := bytes.Repeat([]byte("havnbyte-durable-data-"), 5000)
	wantHash := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(wantHash[:])

	// Cannot reserve more than free - reserveBytes.
	if _, err := s.Reserve(9 * 1024 * 1024); !errors.Is(err, types.ErrInsufficientDisk) {
		t.Fatalf("expected ErrInsufficientDisk, got %v", err)
	}

	res, err := s.Reserve(int64(len(payload)))
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	defer res.Release()

	staged, err := s.WriteStream("objects", bytes.NewReader(payload), int64(len(payload)), res)
	if err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if staged.SHA256Hex != wantSHA || staged.SizeBytes != int64(len(payload)) {
		t.Fatalf("hash/size mismatch: got %s (%d), want %s (%d)", staged.SHA256Hex, staged.SizeBytes, wantSHA, len(payload))
	}

	// Lease prevents removal while reading.
	f, release, err := s.OpenRead(staged.RelPath)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if err := s.Remove(staged.RelPath); !errors.Is(err, types.ErrConflict) {
		t.Fatalf("expected ErrConflict when leased, got %v", err)
	}
	got, _ := io.ReadAll(f)
	release()
	if !bytes.Equal(got, payload) {
		t.Fatal("read bytes do not match payload")
	}

	// Path traversal blocked.
	if _, err := s.FullPath("../escape"); !errors.Is(err, types.ErrInvalidInput) {
		t.Fatalf("expected traversal rejection, got %v", err)
	}

	// Silent corruption detected.
	if err := os.WriteFile(staged.FullPath, []byte("corrupted"), 0o600); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	if _, _, err := s.VerifyFile(staged.RelPath, wantSHA); !errors.Is(err, types.ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}

	if err := s.Remove(staged.RelPath); err != nil {
		t.Fatalf("Remove after release: %v", err)
	}
}
