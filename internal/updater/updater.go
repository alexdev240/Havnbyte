package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
)

// Manifest describes a signed Havnbyte release artifact.
type Manifest struct {
	Version    string `json:"version"`
	Channel    string `json:"channel"` // "stable" or "preview"
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	SHA256Hex  string `json:"sha256"`
	ReleasedAt string `json:"releasedAt"`
	MinGo      string `json:"minGo,omitempty"`
}

// SignedManifest wraps the canonical JSON manifest bytes and its Ed25519 signature.
type SignedManifest struct {
	ManifestJSON string `json:"manifestJson"`
	SignatureB64 string `json:"signature"`
}

// Policy controls which updates apply automatically.
type Policy struct {
	Channel        string `json:"channel"` // "stable" or "preview"
	AutoPatch      bool   `json:"autoPatch"`
	AutoMinor      bool   `json:"autoMinor"` // default false (explicit upgrade)
	AutoMajor      bool   `json:"autoMajor"` // default false (manual upgrade)
	OfflineEnabled bool   `json:"offline"`
}

// DefaultPolicy implements approved defaults: auto stable patches, explicit minor & manual major.
func DefaultPolicy() Policy {
	return Policy{Channel: "stable", AutoPatch: true, AutoMinor: false, AutoMajor: false}
}

// ShouldAutoApply decides whether targetVer should apply automatically under policy.
func ShouldAutoApply(currentVer, targetVer string, p Policy) bool {
	if p.OfflineEnabled {
		return false
	}
	cmaj, cmin, cpat, ok1 := parseSemver(currentVer)
	tmaj, tmin, tpat, ok2 := parseSemver(targetVer)
	if !ok1 || !ok2 {
		return false
	}
	if tmaj > cmaj {
		return p.AutoMajor
	}
	if tmaj == cmaj && tmin > cmin {
		return p.AutoMinor
	}
	if tmaj == cmaj && tmin == cmin && tpat > cpat {
		return p.AutoPatch
	}
	return false
}

// VerifyArtifact verifies the Ed25519 signature against the pinned trust root public key,
// validates OS/Arch compatibility, and checks the SHA-256 hash of binaryPath.
func VerifyArtifact(pubKey ed25519.PublicKey, sm SignedManifest, binaryPath, expectedOS, expectedArch string) (*Manifest, error) {
	if len(pubKey) != ed25519.PublicKeySize {
		return nil, errors.New("updater: invalid pinned public key")
	}
	sig, err := base64.StdEncoding.DecodeString(sm.SignatureB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("updater: malformed signature")
	}
	if !ed25519.Verify(pubKey, []byte(sm.ManifestJSON), sig) {
		return nil, errors.New("updater: signature verification failed")
	}
	var m Manifest
	if err := json.Unmarshal([]byte(sm.ManifestJSON), &m); err != nil {
		return nil, fmt.Errorf("updater: invalid manifest JSON: %w", err)
	}
	if expectedOS == "" {
		expectedOS = runtime.GOOS
	}
	if expectedArch == "" {
		expectedArch = runtime.GOARCH
	}
	if m.OS != expectedOS || m.Arch != expectedArch {
		return nil, fmt.Errorf("updater: architecture mismatch (got %s/%s, want %s/%s)", m.OS, m.Arch, expectedOS, expectedArch)
	}
	gotHash, err := fileSHA256(binaryPath)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(gotHash, m.SHA256Hex) {
		return nil, fmt.Errorf("updater: binary checksum mismatch (got %s, want %s)", gotHash, m.SHA256Hex)
	}
	return &m, nil
}

// Transaction encapsulates a safe binary + SQLite state upgrade with automatic rollback.
type Transaction struct {
	BinaryPath  string
	BackupDir   string
	DB          *catalog.DB
	DBPath      string                          // Optional explicit path if DB is nil (when service is already stopped)
	StopFn      func(ctx context.Context) error // Stops running service BEFORE snapshot/swap/rollback
	RestartFn   func(ctx context.Context) error // Starts service after swap/rollback
	HealthCheck func(ctx context.Context) error // Must check local health/DB/cache ONLY — never cloud outages!
}

// Apply stops the service safely, backs up the current binary and consistent SQLite WAL snapshot,
// swaps in newBinaryPath, invokes RestartFn, runs local HealthCheck, and automatically
// stops and rolls back BOTH binary and database snapshot if restart or health verification fails.
func (t *Transaction) Apply(ctx context.Context, newBinaryPath string) error {
	if err := os.MkdirAll(t.BackupDir, 0o700); err != nil {
		return err
	}
	prevBin := filepath.Join(t.BackupDir, "havnbyte.prev")
	prevDB := filepath.Join(t.BackupDir, "havnbyte.prev.db")

	// 1. Stop live service before snapshotting/swapping so no process writes during upgrade.
	if t.StopFn != nil {
		if err := t.StopFn(ctx); err != nil {
			return fmt.Errorf("updater: stop service: %w", err)
		}
	}

	// 2. Back up current binary.
	if err := copyFile(t.BinaryPath, prevBin, 0o755); err != nil {
		if t.RestartFn != nil {
			_ = t.RestartFn(ctx)
		}
		return fmt.Errorf("updater: backup binary: %w", err)
	}

	// 3. Consistent SQLite WAL snapshot before touching binary/schema.
	dbPath := t.DBPath
	if t.DB != nil {
		dbPath = t.DB.Path()
		if err := t.DB.Snapshot(ctx, prevDB); err != nil {
			if t.RestartFn != nil {
				_ = t.RestartFn(ctx)
			}
			return fmt.Errorf("updater: snapshot db: %w", err)
		}
		// Close handle before swap so restarted service has exclusive writer access.
		_ = t.DB.Close()
	}

	// 4. Stage and atomically swap binary.
	staged := t.BinaryPath + ".new"
	if err := copyFile(newBinaryPath, staged, 0o755); err != nil {
		if t.RestartFn != nil {
			_ = t.RestartFn(ctx)
		}
		return fmt.Errorf("updater: stage new binary: %w", err)
	}
	if err := os.Rename(staged, t.BinaryPath); err != nil {
		_ = os.Remove(staged)
		if t.RestartFn != nil {
			_ = t.RestartFn(ctx)
		}
		return fmt.Errorf("updater: swap binary: %w", err)
	}

	// 5. Restart and verify local health (explicitly NOT failing on Drive/cloud outage!).
	var runErr error
	if t.RestartFn != nil {
		runErr = t.RestartFn(ctx)
	}
	if runErr == nil && t.HealthCheck != nil {
		runErr = t.HealthCheck(ctx)
	}
	if runErr == nil {
		return nil
	}

	// 6. Stop failed candidate, then roll back binary and database snapshot atomically.
	var rbErrs []string
	if t.StopFn != nil {
		if err := t.StopFn(ctx); err != nil {
			rbErrs = append(rbErrs, "stop failed candidate: "+err.Error())
		}
	}
	if err := copyFile(prevBin, staged, 0o755); err != nil {
		rbErrs = append(rbErrs, "copy prev binary: "+err.Error())
	} else if err := os.Rename(staged, t.BinaryPath); err != nil {
		rbErrs = append(rbErrs, "swap prev binary: "+err.Error())
	}
	if dbPath != "" {
		if _, err := os.Stat(prevDB); err == nil {
			dbTmp := dbPath + ".restore-tmp"
			if err := copyFile(prevDB, dbTmp, 0o600); err != nil {
				rbErrs = append(rbErrs, "stage prev db: "+err.Error())
			} else {
				_ = os.Remove(dbPath + "-wal")
				_ = os.Remove(dbPath + "-shm")
				if err := os.Rename(dbTmp, dbPath); err != nil {
					_ = os.Remove(dbTmp)
					rbErrs = append(rbErrs, "restore prev db: "+err.Error())
				}
			}
		}
	}
	if t.RestartFn != nil {
		if err := t.RestartFn(ctx); err != nil {
			rbErrs = append(rbErrs, "restart previous binary: "+err.Error())
		}
	}
	if len(rbErrs) > 0 {
		return fmt.Errorf("updater: upgrade failed (%v) AND rollback errors (%s)", runErr, strings.Join(rbErrs, "; "))
	}
	return fmt.Errorf("updater: upgrade failed and rolled back cleanly: %w", runErr)
}

// LocalHealthProbe checks /healthz and /readyz on the local management URL.
// Explicitly treats 503 with status="degraded" (cloud/Drive outage) as healthy enough
// to avoid rollback loops during a Google Drive outage.
func LocalHealthProbe(ctx context.Context, baseURL string) error {
	cli := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/readyz", nil)
	if err != nil {
		return err
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var body struct {
		Status   string `json:"status"`
		Database string `json:"database"`
		Cache    string `json:"cache"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	// Cloud outage alone must NOT trigger rollback.
	if body.Status == "degraded" && body.Database != "error" && body.Cache != "unavailable" {
		return nil
	}
	return fmt.Errorf("local health check failed: http %d status=%s db=%s cache=%s", resp.StatusCode, body.Status, body.Database, body.Cache)
}

func parseSemver(v string) (maj, min, pat int, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	var err error
	maj, err = strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, 0, false
	}
	min, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, 0, false
	}
	pat, err = strconv.Atoi(parts[2])
	if err != nil {
		return 0, 0, 0, false
	}
	return maj, min, pat, true
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
