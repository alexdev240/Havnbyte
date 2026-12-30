package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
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
	case "version":
		fmt.Printf("havnbyte %s (%s/%s, commit %s)\n", version.Version, runtime.GOOS, runtime.GOARCH, version.BuildCommit)
	default:
		// Support flags passed directly without subcommand for convenience.
		if len(os.Args[1]) > 0 && os.Args[1][0] == '-' {
			if err := runServe(os.Args[1:]); err != nil {
				slog.Error("server failed", "err", err)
				os.Exit(1)
			}
			return
		}
		fmt.Fprintf(os.Stderr, "usage: havnbyte [serve|version] [flags]\n")
		os.Exit(2)
	}
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "./data", "directory holding SQLite catalog and local master key")
	cacheDir := fs.String("cache-dir", "./cache", "dedicated staging and cache volume directory")
	mgmtAddr := fs.String("mgmt-addr", ":8080", "management HTTP(S) listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	keyPath := filepath.Join(*dataDir, "master.key")
	if _, err := crypto.LoadOrCreateKeyFile(keyPath); err != nil {
		return fmt.Errorf("init master key: %w", err)
	}

	dbPath := filepath.Join(*dataDir, "havnbyte.db")
	db, err := catalog.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open catalog: %w", err)
	}
	defer func() { _ = db.Close() }()

	if err := os.MkdirAll(*cacheDir, 0o700); err != nil {
		return fmt.Errorf("init cache dir: %w", err)
	}

	uiHandler, err := web.Handler()
	if err != nil {
		return fmt.Errorf("load embedded web assets: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := db.QuickCheck(r.Context()); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unready"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	})
	mux.Handle("/", uiHandler)

	srv := &http.Server{
		Addr:              *mgmtAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		slog.Info("havnbyte management listener started", "addr", *mgmtAddr, "version", version.Version)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
