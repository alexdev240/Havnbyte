package catalog

import (
	"context"
	"path/filepath"
	"testing"
)

func TestOpenMigrateSnapshotAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "havnbyte.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	if err := db.QuickCheck(ctx); err != nil {
		t.Fatalf("QuickCheck: %v", err)
	}

	ver, err := db.MigrationVersion(ctx)
	if err != nil || ver != "0001_initial.sql" {
		t.Fatalf("MigrationVersion: ver=%q err=%v", ver, err)
	}

	// Verify WAL + FULL synchronous mode.
	var mode string
	if err := db.SQL().QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var syncMode int
	if err := db.SQL().QueryRowContext(ctx, "PRAGMA synchronous;").Scan(&syncMode); err != nil {
		t.Fatalf("synchronous: %v", err)
	}
	if syncMode != 2 { // 2 == FULL
		t.Fatalf("synchronous = %d, want 2 (FULL)", syncMode)
	}

	if err := db.SetSetting(ctx, "setup.complete", "true"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	val, ok, err := db.GetSetting(ctx, "setup.complete")
	if err != nil || !ok || val != "true" {
		t.Fatalf("GetSetting: val=%q ok=%v err=%v", val, ok, err)
	}

	snapPath := filepath.Join(dir, "snap", "backup.db")
	if err := db.Snapshot(ctx, snapPath); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	snap, err := Open(snapPath)
	if err != nil {
		t.Fatalf("Open snapshot: %v", err)
	}
	defer func() { _ = snap.Close() }()
	sval, sok, err := snap.GetSetting(ctx, "setup.complete")
	if err != nil || !sok || sval != "true" {
		t.Fatalf("snapshot setting mismatch: val=%q ok=%v err=%v", sval, sok, err)
	}
}
