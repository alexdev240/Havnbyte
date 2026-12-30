package google_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/drive/fakedrive"
	"github.com/alexdev240/havnbyte/internal/drive/google"
	"github.com/alexdev240/havnbyte/internal/types"
)

func TestResumableUploadResumeFaultsAndTrash(t *testing.T) {
	srv := fakedrive.NewServer()
	defer srv.Close()

	client := google.NewClient(google.Options{
		BaseURL: srv.URL(),
		TokenProvider: func(context.Context) (string, error) {
			return "test-token", nil
		},
	})
	ctx := context.Background()

	root, err := client.EnsureFolder(ctx, "", "Backups", drive.BuildAppProperties("", "root", "0", "Backups", "", "folder"))
	if err != nil {
		t.Fatalf("EnsureFolder root: %v", err)
	}
	bucket, err := client.EnsureFolder(ctx, root.ID, "amp", drive.BuildAppProperties("b1", "bucket-amp", "0", "amp", "", "folder"))
	if err != nil {
		t.Fatalf("EnsureFolder bucket: %v", err)
	}

	payload := bytes.Repeat([]byte("HavnbyteDriveChunkData0123456789"), 20000) // ~640 KiB
	total := int64(len(payload))
	wantSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(wantSum[:])

	sess, err := client.InitResumableUpload(ctx, drive.ResumableInit{
		Name:          "world.zip",
		ParentID:      bucket.ID,
		MimeType:      "application/zip",
		TotalSize:     total,
		AppProperties: drive.BuildAppProperties("b1", "obj-1", "gen-1", "Minecraft/world.zip", wantSHA, "uploading"),
	})
	if err != nil {
		t.Fatalf("InitResumableUpload: %v", err)
	}

	// Inject mid-chunk drop with partial acceptance (100 KiB accepted before 503).
	srv.Faults.FailNextChunkCount = 1
	srv.Faults.PartialAcceptOnDrop = 100 * 1024

	chunk1 := int64(256 * 1024)
	if _, err := client.UploadChunk(ctx, sess, 0, bytes.NewReader(payload[:chunk1]), chunk1, total); !errors.Is(err, types.ErrDriveUnavailable) {
		t.Fatalf("expected ErrDriveUnavailable on injected fault, got %v", err)
	}

	// Probe server offset and resume cleanly.
	probe, err := client.ProbeUploadOffset(ctx, sess, total)
	if err != nil {
		t.Fatalf("ProbeUploadOffset: %v", err)
	}
	if probe.Committed != 100*1024 {
		t.Fatalf("expected committed offset %d, got %d", 100*1024, probe.Committed)
	}

	// Inject 429 with Retry-After.
	srv.Faults.RateLimitNextCount = 1
	srv.Faults.RateLimitRetryAfter = 3 * time.Second
	_, err = client.UploadChunk(ctx, sess, probe.Committed, bytes.NewReader(payload[probe.Committed:]), total-probe.Committed, total)
	var ra *drive.RetryAfterError
	if !errors.As(err, &ra) || ra.Delay != 3*time.Second {
		t.Fatalf("expected RetryAfterError(3s), got %v", err)
	}

	// Complete remaining bytes.
	res, err := client.UploadChunk(ctx, sess, probe.Committed, bytes.NewReader(payload[probe.Committed:]), total-probe.Committed, total)
	if err != nil {
		t.Fatalf("UploadChunk final: %v", err)
	}
	if !res.Completed || res.File == nil || res.File.SHA256Checksum != wantSHA {
		t.Fatalf("unexpected completion result: %+v", res)
	}

	// Range download check.
	rc, _, err := client.Download(ctx, res.File.ID, 100, 199)
	if err != nil {
		t.Fatalf("Download range: %v", err)
	}
	gotRange, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(gotRange, payload[100:200]) {
		t.Fatal("range download mismatch")
	}

	// Trash and restore.
	if err := client.TrashFile(ctx, res.File.ID); err != nil {
		t.Fatalf("TrashFile: %v", err)
	}
	trashed, err := client.GetFile(ctx, res.File.ID)
	if err != nil || !trashed.Trashed {
		t.Fatalf("expected trashed=true, got %+v err=%v", trashed, err)
	}
	restored, err := client.RestoreFromTrash(ctx, res.File.ID)
	if err != nil || restored.Trashed {
		t.Fatalf("expected restored trashed=false, got %+v err=%v", restored, err)
	}

	// Quota check.
	q, err := client.GetQuota(ctx)
	if err != nil || q.UsageInDrive != total {
		t.Fatalf("GetQuota: q=%+v err=%v", q, err)
	}
}
