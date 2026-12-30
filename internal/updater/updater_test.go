package updater_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/updater"
)

func TestSignatureVerificationRollbackAndCloudOutageTolerance(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	dir := t.TempDir()

	curBin := filepath.Join(dir, "havnbyte")
	newBin := filepath.Join(dir, "havnbyte.new-release")
	_ = os.WriteFile(curBin, []byte("v1.0.0-binary"), 0o755)
	newPayload := []byte("v1.0.1-binary")
	_ = os.WriteFile(newBin, newPayload, 0o755)
	sum := sha256.Sum256(newPayload)

	manifest := updater.Manifest{
		Version: "1.0.1", Channel: "stable", OS: "linux", Arch: "amd64",
		SHA256Hex: hex.EncodeToString(sum[:]),
	}
	mRaw, _ := json.Marshal(manifest)
	sm := updater.SignedManifest{
		ManifestJSON: string(mRaw),
		SignatureB64: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, mRaw)),
	}

	// Valid signature + arch + hash passes.
	if _, err := updater.VerifyArtifact(pub, sm, newBin, "linux", "amd64"); err != nil {
		t.Fatalf("VerifyArtifact valid failed: %v", err)
	}
	// Wrong arch rejected.
	if _, err := updater.VerifyArtifact(pub, sm, newBin, "linux", "arm64"); err == nil {
		t.Fatal("expected arch mismatch rejection")
	}
	// Tampered signature rejected.
	bad := sm
	bad.ManifestJSON = string(mRaw) + " "
	if _, err := updater.VerifyArtifact(pub, bad, newBin, "linux", "amd64"); err == nil {
		t.Fatal("expected tampered manifest rejection")
	}
	// Tampered binary rejected.
	_ = os.WriteFile(newBin, []byte("tampered"), 0o755)
	if _, err := updater.VerifyArtifact(pub, sm, newBin, "linux", "amd64"); err == nil {
		t.Fatal("expected tampered binary rejection")
	}
	_ = os.WriteFile(newBin, newPayload, 0o755)

	// Policy matrix.
	p := updater.DefaultPolicy()
	if !updater.ShouldAutoApply("1.0.0", "1.0.1", p) {
		t.Fatal("patch update should auto-apply under default policy")
	}
	if updater.ShouldAutoApply("1.0.0", "1.1.0", p) {
		t.Fatal("minor update should require explicit upgrade under default policy")
	}
	if updater.ShouldAutoApply("1.0.0", "2.0.0", p) {
		t.Fatal("major update should require manual upgrade under default policy")
	}

	// Rollback on simulated health failure preserves original binary and SQLite state!
	dbPath := filepath.Join(dir, "havnbyte.db")
	db, err := catalog.Open(dbPath)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	ctx := context.Background()
	_ = db.SetSetting(ctx, "version_state", "good-v1.0.0")

	tx := &updater.Transaction{
		BinaryPath: curBin,
		BackupDir:  filepath.Join(dir, "backups"),
		DB:         db,
		HealthCheck: func(context.Context) error {
			return errors.New("simulated post-upgrade migration crash")
		},
	}
	if err := tx.Apply(ctx, newBin); err == nil {
		t.Fatal("expected error when health check fails")
	}
	gotBin, _ := os.ReadFile(curBin)
	if string(gotBin) != "v1.0.0-binary" {
		t.Fatalf("expected rolled-back binary v1.0.0-binary, got %q", gotBin)
	}
	dbAfter, err := catalog.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen rolled-back db: %v", err)
	}
	defer func() { _ = dbAfter.Close() }()
	val, ok, _ := dbAfter.GetSetting(ctx, "version_state")
	if !ok || val != "good-v1.0.0" {
		t.Fatalf("rolled-back db lost state: val=%q ok=%v", val, ok)
	}

	// Cloud/Drive outage (503 status=degraded with healthy DB/cache) MUST NOT trigger rollback!
	degradedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"degraded","openCritical":true}`))
	}))
	defer degradedSrv.Close()
	if err := updater.LocalHealthProbe(ctx, degradedSrv.URL); err != nil {
		t.Fatalf("Drive outage should NOT fail updater health probe: %v", err)
	}
	dbBadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"unready","database":"error"}`))
	}))
	defer dbBadSrv.Close()
	if err := updater.LocalHealthProbe(ctx, dbBadSrv.URL); err == nil {
		t.Fatal("database error MUST fail updater health probe and trigger rollback")
	}
}
