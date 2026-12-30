package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/drive/google"
	"github.com/alexdev240/havnbyte/internal/mgmt"
	"github.com/alexdev240/havnbyte/internal/ops"
	"github.com/alexdev240/havnbyte/internal/s3gw"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/transfer"
	"github.com/alexdev240/havnbyte/internal/types"
	"github.com/alexdev240/havnbyte/internal/updater"
	"github.com/alexdev240/havnbyte/internal/version"
	"github.com/alexdev240/havnbyte/web"
)

func main() {
	if len(os.Args) < 2 {
		if err := runServe(nil); err != nil {
			slog.Error("server failed", "err", err)
			os.Exit(1)
		}
		return
	}

	switch os.Args[1] {
	case "serve":
		if err := runServe(os.Args[2:]); err != nil {
			slog.Error("server failed", "err", err)
			os.Exit(1)
		}
	case "reset-password":
		if err := runResetPassword(os.Args[2:]); err != nil {
			slog.Error("password reset failed", "err", err)
			os.Exit(1)
		}
	case "updater":
		if err := runUpdater(os.Args[2:]); err != nil {
			slog.Error("updater failed", "err", err)
			os.Exit(1)
		}
	case "sign-manifest":
		if err := runSignManifest(os.Args[2:]); err != nil {
			slog.Error("sign-manifest failed", "err", err)
			os.Exit(1)
		}
	case "version":
		fmt.Printf("havnbyte %s (%s/%s, commit %s)\n", version.Version, runtime.GOOS, runtime.GOARCH, version.BuildCommit)
	default:
		if len(os.Args[1]) > 0 && os.Args[1][0] == '-' {
			if err := runServe(os.Args[1:]); err != nil {
				slog.Error("server failed", "err", err)
				os.Exit(1)
			}
			return
		}
		fmt.Fprintf(os.Stderr, "usage: havnbyte [serve|reset-password|updater|sign-manifest|version] [flags]\n")
		os.Exit(2)
	}
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "./data", "directory holding SQLite catalog and local master key")
	cacheDir := fs.String("cache-dir", "./cache", "dedicated staging and cache volume directory")
	mgmtAddr := fs.String("mgmt-addr", ":8080", "management HTTP(S) listen address")
	s3Addr := fs.String("s3-addr", ":9000", "S3 API HTTP(S) listen address")
	s3BaseDomain := fs.String("s3-base-domain", "", "optional base domain for virtual-hosted-style S3 URLs")
	s3Endpoint := fs.String("s3-endpoint", "", "advertised S3 endpoint URL shown in setup wizard")
	region := fs.String("region", "us-east-1", "default S3 region")
	if err := fs.Parse(args); err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	keyPath := filepath.Join(*dataDir, "master.key")
	kr, err := crypto.LoadOrCreateKeyFile(keyPath)
	if err != nil {
		return fmt.Errorf("init master key: %w", err)
	}

	dbPath := filepath.Join(*dataDir, "havnbyte.db")
	db, err := catalog.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open catalog: %w", err)
	}
	defer func() { _ = db.Close() }()

	store, err := staging.New(staging.Options{Root: *cacheDir})
	if err != nil {
		return fmt.Errorf("init cache store: %w", err)
	}

	oauth := mgmt.NewOAuthManager(db, kr)
	var drvAdapter drive.Adapter
	if gCfg, err := oauth.LoadGoogleConfig(context.Background()); err == nil && gCfg.RefreshToken != "" {
		drvAdapter = google.NewClient(google.Options{TokenProvider: oauth.TokenProvider})
	}

	sseHub := mgmt.NewSSEHub()
	var opsSvc *ops.Service

	var globalQuota int64
	if genJSON, ok, err := db.GetSetting(context.Background(), "general"); err == nil && ok {
		var gen struct {
			GlobalQuotaBytes int64 `json:"globalQuotaBytes"`
		}
		if json.Unmarshal([]byte(genJSON), &gen) == nil && gen.GlobalQuotaBytes > 0 {
			globalQuota = gen.GlobalQuotaBytes
		}
	}

	engine := transfer.NewEngine(transfer.Options{
		DB:               db,
		Keyring:          kr,
		Staging:          store,
		Drive:            drvAdapter,
		GlobalQuotaBytes: globalQuota,
		EventSink: func(evt types.UIEvent) {
			sseHub.Broadcast(evt)
		},
		IncidentSink: func(kind string, inc *types.Incident) {
			if opsSvc != nil {
				opsSvc.NotifyIncident(context.Background(), kind, inc)
			}
		},
	})

	opsSvc = ops.NewService(ops.Options{
		DB:      db,
		Keyring: kr,
		Staging: store,
		Engine:  engine,
		DriveFn: func() drive.Adapter {
			if gCfg, err := oauth.LoadGoogleConfig(context.Background()); err == nil && gCfg.RefreshToken != "" {
				return google.NewClient(google.Options{TokenProvider: oauth.TokenProvider})
			}
			return nil
		},
	})

	tlsDir := filepath.Join(*dataDir, "tls")
	certPath, keyFile := findTLSFiles(tlsDir)
	tlsEnabled := certPath != "" && keyFile != ""

	advertisedS3 := *s3Endpoint
	if advertisedS3 == "" {
		scheme := "http"
		if tlsEnabled {
			scheme = "https"
		}
		advertisedS3 = formatListenURL(scheme, *s3Addr)
	}

	auth := mgmt.NewAuthManager(db, *dataDir, tlsEnabled, time.Now)
	if claimTok, err := auth.EnsureClaimToken(context.Background()); err == nil && claimTok != "" {
		scheme := "http"
		if tlsEnabled {
			scheme = "https"
		}
		slog.Info(mgmt.FormatSetupClaimHint(formatListenURL(scheme, *mgmtAddr), claimTok))
	}

	uiHandler, err := web.Handler()
	if err != nil {
		return fmt.Errorf("load embedded web assets: %w", err)
	}

	mgmtSrv := mgmt.NewServer(mgmt.Options{
		DB:         db,
		Keyring:    kr,
		Staging:    store,
		Engine:     engine,
		Auth:       auth,
		OAuth:      oauth,
		SSE:        sseHub,
		DataDir:    *dataDir,
		S3Endpoint: advertisedS3,
		UIHandler:  uiHandler,
		Ops:        opsSvc,
	})

	s3Handler := s3gw.NewServer(engine, s3gw.Options{
		BaseDomain: *s3BaseDomain,
		Region:     *region,
	})

	httpMgmt := &http.Server{
		Addr:              *mgmtAddr,
		Handler:           mgmtSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	httpS3 := &http.Server{
		Addr:              *s3Addr,
		Handler:           s3Handler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go engine.Run(ctx)
	go opsSvc.Run(ctx)

	errCh := make(chan error, 2)
	go func() {
		slog.Info("havnbyte management listener started", "addr", *mgmtAddr, "tls", tlsEnabled, "version", version.Version)
		var serveErr error
		if tlsEnabled {
			serveErr = httpMgmt.ListenAndServeTLS(certPath, keyFile)
		} else {
			serveErr = httpMgmt.ListenAndServe()
		}
		if serveErr != nil && serveErr != http.ErrServerClosed {
			errCh <- fmt.Errorf("mgmt listener: %w", serveErr)
		}
	}()
	go func() {
		slog.Info("havnbyte S3 listener started", "addr", *s3Addr, "tls", tlsEnabled)
		var serveErr error
		if tlsEnabled {
			serveErr = httpS3.ListenAndServeTLS(certPath, keyFile)
		} else {
			serveErr = httpS3.ListenAndServe()
		}
		if serveErr != nil && serveErr != http.ErrServerClosed {
			errCh <- fmt.Errorf("s3 listener: %w", serveErr)
		}
	}()

	select {
	case err := <-errCh:
		stop()
		return err
	case <-ctx.Done():
		slog.Info("shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = httpS3.Shutdown(shutdownCtx)
		_ = httpMgmt.Shutdown(shutdownCtx)
		return nil
	}
}

func runResetPassword(args []string) error {
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "./data", "directory holding SQLite catalog")
	password := fs.String("password", "", "new local owner password (min 10 chars)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	db, err := catalog.Open(filepath.Join(*dataDir, "havnbyte.db"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	auth := mgmt.NewAuthManager(db, *dataDir, false, time.Now)
	if err := auth.ResetLocalPassword(context.Background(), *password); err != nil {
		return err
	}
	fmt.Println("Owner password reset and all existing sessions cleared.")
	return nil
}

func runSignManifest(args []string) error {
	fs := flag.NewFlagSet("sign-manifest", flag.ContinueOnError)
	binPath := fs.String("binary", "", "path to release binary")
	ver := fs.String("version", "", "release semver version (e.g. v1.0.0)")
	channel := fs.String("channel", "stable", "release channel (stable or preview)")
	goos := fs.String("os", runtime.GOOS, "target OS")
	goarch := fs.String("arch", runtime.GOARCH, "target architecture")
	keyFile := fs.String("key-file", "", "file containing base64 Ed25519 private key (or set HAVNBYTE_SIGNING_KEY_B64)")
	outPath := fs.String("out", "", "output manifest JSON path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *binPath == "" || *ver == "" || *outPath == "" {
		return fmt.Errorf("--binary, --version, and --out are required")
	}
	keyB64 := strings.TrimSpace(os.Getenv("HAVNBYTE_SIGNING_KEY_B64"))
	if keyB64 == "" && *keyFile != "" {
		raw, err := os.ReadFile(*keyFile)
		if err != nil {
			return fmt.Errorf("read signing key file: %w", err)
		}
		keyB64 = strings.TrimSpace(string(raw))
	}
	if keyB64 == "" {
		return fmt.Errorf("missing Ed25519 signing key (set HAVNBYTE_SIGNING_KEY_B64 or --key-file)")
	}
	privRaw, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil || len(privRaw) != ed25519.PrivateKeySize {
		return fmt.Errorf("invalid base64 Ed25519 private key")
	}
	sm, err := updater.SignManifest(ed25519.PrivateKey(privRaw), *binPath, *ver, *channel, *goos, *goarch)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(sm, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*outPath, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("Signed manifest written to %s (%s %s/%s)\n", *outPath, *ver, *goos, *goarch)
	return nil
}

func runUpdater(args []string) error {
	fs := flag.NewFlagSet("updater", flag.ContinueOnError)
	pubKeyB64 := fs.String("pubkey", "", "override base64 Ed25519 trust root public key")
	allowCustomKey := fs.Bool("allow-custom-pubkey", false, "explicitly permit --pubkey override when overriding/missing compiled-in trust root")
	allowDowngrade := fs.Bool("allow-downgrade", false, "permit installing an older version than currently running")
	manifestFile := fs.String("manifest", "", "path to signed manifest JSON")
	newBin := fs.String("binary", "", "path to candidate binary")
	targetBin := fs.String("target", "/usr/local/bin/havnbyte", "installed binary path")
	backupDir := fs.String("backup-dir", "/var/lib/havnbyte/update-backups", "backup directory")
	dataDir := fs.String("data-dir", "/var/lib/havnbyte", "data directory")
	healthURL := fs.String("health-url", "http://127.0.0.1:8080", "local management URL for post-boot check")
	stopCmd := fs.String("stop-cmd", defaultStopCmd(), "command to stop service before snapshot/swap")
	restartCmd := fs.String("restart-cmd", defaultRestartCmd(), "command to restart service after swap/rollback")
	if err := fs.Parse(args); err != nil {
		return err
	}
	selectedKey := updater.PinnedPublicKeyB64
	if *pubKeyB64 != "" {
		if !*allowCustomKey {
			return fmt.Errorf("--pubkey override requires --allow-custom-pubkey")
		}
		selectedKey = *pubKeyB64
	}
	if selectedKey == "" {
		return fmt.Errorf("no compiled-in release trust root public key; build release with PinnedPublicKeyB64 or pass --pubkey with --allow-custom-pubkey for testing")
	}
	pubRaw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(selectedKey))
	if err != nil || len(pubRaw) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid Ed25519 public key")
	}
	smRaw, err := os.ReadFile(*manifestFile)
	if err != nil {
		return err
	}
	var sm updater.SignedManifest
	if err := json.Unmarshal(smRaw, &sm); err != nil {
		return err
	}
	m, err := updater.VerifyArtifactWithCurrent(ed25519.PublicKey(pubRaw), sm, *newBin, runtime.GOOS, runtime.GOARCH, version.Version, *allowDowngrade)
	if err != nil {
		return err
	}
	db, err := catalog.Open(filepath.Join(*dataDir, "havnbyte.db"))
	if err != nil {
		return err
	}
	runShell := func(cmdStr string) func(context.Context) error {
		if strings.TrimSpace(cmdStr) == "" {
			return nil
		}
		parts := strings.Fields(cmdStr)
		return func(ctx context.Context) error {
			cmd := exec.CommandContext(ctx, parts[0], parts[1:]...)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("%s: %w (%s)", cmdStr, err, strings.TrimSpace(string(out)))
			}
			return nil
		}
	}
	tx := &updater.Transaction{
		BinaryPath:  *targetBin,
		BackupDir:   *backupDir,
		DB:          db,
		StopFn:      runShell(*stopCmd),
		RestartFn:   runShell(*restartCmd),
		HealthCheck: func(ctx context.Context) error { return updater.LocalHealthProbe(ctx, *healthURL) },
	}
	if err := tx.Apply(context.Background(), *newBin); err != nil {
		return err
	}
	fmt.Printf("Verified and applied Havnbyte %s (%s/%s)\n", m.Version, m.OS, m.Arch)
	return nil
}

func defaultStopCmd() string {
	if runtime.GOOS == "linux" {
		return "systemctl stop havnbyte"
	}
	return ""
}

func defaultRestartCmd() string {
	if runtime.GOOS == "linux" {
		return "systemctl restart havnbyte"
	}
	return ""
}

func formatListenURL(scheme, addr string) string {
	if strings.HasPrefix(addr, ":") {
		return fmt.Sprintf("%s://localhost%s", scheme, addr)
	}
	return fmt.Sprintf("%s://%s", scheme, addr)
}

func findTLSFiles(tlsDir string) (certPath, keyPath string) {
	for _, pair := range [][2]string{
		{"custom.crt", "custom.key"},
		{"server.crt", "server.key"},
	} {
		cp := filepath.Join(tlsDir, pair[0])
		kp := filepath.Join(tlsDir, pair[1])
		if _, err1 := os.Stat(cp); err1 == nil {
			if _, err2 := os.Stat(kp); err2 == nil {
				return cp, kp
			}
		}
	}
	return "", ""
}
