package updater_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/updater"
)

func TestSignVerifyDowngradeAndSafeRestartOrdering(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	dir := t.TempDir()
	curBin := filepath.Join(dir, "havnbyte")
	newBin := filepath.Join(dir, "havnbyte-1.0.2")
	oldBin := filepath.Join(dir, "havnbyte-0.9.0")
	_ = os.WriteFile(curBin, []byte("v1.0.1"), 0o755)
	_ = os.WriteFile(newBin, []byte("v1.0.2"), 0o755)
	_ = os.WriteFile(oldBin, []byte("v0.9.0"), 0o755)

	sm, err := updater.SignManifest(priv, newBin, "v1.0.2", "stable", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatalf("SignManifest: %v", err)
	}
	m, err := updater.VerifyArtifactWithCurrent(pub, *sm, newBin, runtime.GOOS, runtime.GOARCH, "v1.0.1", false)
	if err != nil || m.Version != "v1.0.2" {
		t.Fatalf("VerifyArtifactWithCurrent upgrade failed: m=%+v err=%v", m, err)
	}

	// Downgrade rejected by default.
	oldSM, err := updater.SignManifest(priv, oldBin, "v0.9.0", "stable", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatalf("SignManifest old: %v", err)
	}
	if _, err := updater.VerifyArtifactWithCurrent(pub, *oldSM, oldBin, runtime.GOOS, runtime.GOARCH, "v1.0.1", false); err == nil {
		t.Fatal("expected downgrade rejection")
	}
	// Explicit override allows downgrade.
	if _, err := updater.VerifyArtifactWithCurrent(pub, *oldSM, oldBin, runtime.GOOS, runtime.GOARCH, "v1.0.1", true); err != nil {
		t.Fatalf("expected downgrade override to pass: %v", err)
	}

	// Healthy upgrade calls Stop -> Swap -> Restart -> Health in exact order.
	dbPath := filepath.Join(dir, "havnbyte.db")
	db, err := catalog.Open(dbPath)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	ctx := context.Background()
	_ = db.SetSetting(ctx, "queue_marker", `"pending-item-1"`)

	var order []string
	tx := &updater.Transaction{
		BinaryPath: curBin,
		BackupDir:  filepath.Join(dir, "backups"),
		DB:         db,
		StopFn: func(context.Context) error {
			order = append(order, "stop")
			return nil
		},
		RestartFn: func(context.Context) error {
			order = append(order, "restart")
			return nil
		},
		HealthCheck: func(context.Context) error {
			order = append(order, "health")
			return nil
		},
	}
	if err := tx.Apply(ctx, newBin); err != nil {
		t.Fatalf("healthy Apply failed: %v", err)
	}
	wantOrder := []string{"stop", "restart", "health"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("lifecycle order mismatch: got %v want %v", order, wantOrder)
	}
	got, _ := os.ReadFile(curBin)
	if string(got) != "v1.0.2" {
		t.Fatalf("expected upgraded binary v1.0.2, got %q", got)
	}

	// Failed health check stops candidate, rolls back binary & DB, and restarts previous version.
	db2, _ := catalog.Open(dbPath)
	order = nil
	badBin := filepath.Join(dir, "havnbyte-1.0.3-bad")
	_ = os.WriteFile(badBin, []byte("v1.0.3-bad"), 0o755)
	txFail := &updater.Transaction{
		BinaryPath: curBin,
		BackupDir:  filepath.Join(dir, "backups-fail"),
		DB:         db2,
		StopFn:     func(context.Context) error { order = append(order, "stop"); return nil },
		RestartFn:  func(context.Context) error { order = append(order, "restart"); return nil },
		HealthCheck: func(context.Context) error {
			order = append(order, "health")
			return errors.New("db migration failed")
		},
	}
	if err := txFail.Apply(ctx, badBin); err == nil {
		t.Fatal("expected Apply error on health failure")
	}
	wantFailOrder := []string{"stop", "restart", "health", "stop", "restart"}
	if !reflect.DeepEqual(order, wantFailOrder) {
		t.Fatalf("rollback lifecycle order mismatch: got %v want %v", order, wantFailOrder)
	}
	gotAfter, _ := os.ReadFile(curBin)
	if string(gotAfter) != "v1.0.2" {
		t.Fatalf("expected rolled-back binary v1.0.2, got %q", gotAfter)
	}
	dbAfter, err := catalog.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen rolled-back db: %v", err)
	}
	defer func() { _ = dbAfter.Close() }()
	val, ok, _ := dbAfter.GetSetting(ctx, "queue_marker")
	if !ok || val != `"pending-item-1"` {
		t.Fatalf("rollback lost queue marker: val=%q ok=%v", val, ok)
	}
}

func TestCLISignManifestAndVerifyRoundTrip(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	dir := t.TempDir()
	binPath := filepath.Join(dir, "havnbyte-test")
	manifestPath := filepath.Join(dir, "manifest.json")
	_ = os.WriteFile(binPath, []byte("release-payload"), 0o755)

	cmd := exec.Command("go", "run", "../../cmd/havnbyte", "sign-manifest",
		"--binary", binPath,
		"--version", "v1.2.3",
		"--channel", "stable",
		"--os", runtime.GOOS,
		"--arch", runtime.GOARCH,
		"--out", manifestPath,
	)
	cmd.Env = append(os.Environ(), "HAVNBYTE_SIGNING_KEY_B64="+base64.StdEncoding.EncodeToString(priv))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sign-manifest CLI failed: %v\n%s", err, string(out))
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var sm updater.SignedManifest
	if err := json.Unmarshal(raw, &sm); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if _, err := updater.VerifyArtifactWithCurrent(pub, sm, binPath, runtime.GOOS, runtime.GOARCH, "v1.2.0", false); err != nil {
		t.Fatalf("VerifyArtifactWithCurrent on CLI-signed manifest failed: %v", err)
	}
}
