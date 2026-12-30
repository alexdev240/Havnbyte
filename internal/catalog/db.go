package catalog

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DB wraps the SQLite WAL catalog database.
type DB struct {
	sql  *sql.DB
	path string
}

// Open opens (or creates) the SQLite catalog database with WAL, FULL synchronous
// durability, foreign keys, and busy timeout, then applies embedded migrations.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("catalog: create db dir: %w", err)
	}

	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)"
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("catalog: open sqlite: %w", err)
	}
	// SQLite WAL works best with a single writer connection pool in-process to
	// eliminate SQLITE_BUSY contention between goroutines.
	sdb.SetMaxOpenConns(1)
	sdb.SetMaxIdleConns(1)

	if err := sdb.Ping(); err != nil {
		_ = sdb.Close()
		return nil, fmt.Errorf("catalog: ping sqlite: %w", err)
	}

	// Ensure PRAGMAs are active on the opened connection.
	for _, stmt := range []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = FULL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
	} {
		if _, err := sdb.Exec(stmt); err != nil {
			_ = sdb.Close()
			return nil, fmt.Errorf("catalog: exec %q: %w", stmt, err)
		}
	}

	db := &DB{sql: sdb, path: path}
	if err := db.migrate(context.Background()); err != nil {
		_ = sdb.Close()
		return nil, err
	}
	return db, nil
}

// SQL exposes the underlying *sql.DB handle for package queries.
func (d *DB) SQL() *sql.DB { return d.sql }

// Path returns the filesystem path of the SQLite database file.
func (d *DB) Path() string { return d.path }

// Close closes the underlying database connection after a passive checkpoint.
func (d *DB) Close() error {
	_, _ = d.sql.Exec("PRAGMA wal_checkpoint(PASSIVE);")
	return d.sql.Close()
}

// QuickCheck runs SQLite PRAGMA quick_check and returns an error if not "ok".
func (d *DB) QuickCheck(ctx context.Context) error {
	var result string
	if err := d.sql.QueryRowContext(ctx, "PRAGMA quick_check;").Scan(&result); err != nil {
		return fmt.Errorf("catalog: quick_check query: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("catalog: quick_check failed: %s", result)
	}
	return nil
}

// Snapshot creates a transactionally consistent copy of the database (including
// committed WAL contents) at destPath using VACUUM INTO to a temp file followed by atomic rename.
func (d *DB) Snapshot(ctx context.Context, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return fmt.Errorf("catalog: create snapshot dir: %w", err)
	}
	tmpPath := destPath + ".tmp"
	_ = os.Remove(tmpPath)
	escaped := strings.ReplaceAll(tmpPath, "'", "''")
	if _, err := d.sql.ExecContext(ctx, "VACUUM INTO '"+escaped+"';"); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("catalog: vacuum into snapshot: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil && !os.IsNotExist(err) {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("catalog: chmod snapshot: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("catalog: rename snapshot: %w", err)
	}
	return nil
}

// MigrationVersion returns the highest applied migration filename, or empty string.
func (d *DB) MigrationVersion(ctx context.Context) (string, error) {
	var v sql.NullString
	err := d.sql.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations;").Scan(&v)
	if err != nil {
		return "", err
	}
	return v.String, nil
}

func (d *DB) migrate(ctx context.Context) error {
	if _, err := d.sql.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		);
	`); err != nil {
		return fmt.Errorf("catalog: create schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("catalog: read migrations dir: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		version := e.Name()
		var exists int
		if err := d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?;", version).Scan(&exists); err != nil {
			return fmt.Errorf("catalog: check migration %s: %w", version, err)
		}
		if exists > 0 {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + version)
		if err != nil {
			return fmt.Errorf("catalog: read migration %s: %w", version, err)
		}

		tx, err := d.sql.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("catalog: begin migration %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("catalog: apply migration %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?);", version, time.Now().Unix()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("catalog: record migration %s: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("catalog: commit migration %s: %w", version, err)
		}
	}
	return nil
}

// GetSetting retrieves a raw JSON setting value by key. Returns found=false if missing.
func (d *DB) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var val string
	err := d.sql.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = ?;", key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetSetting upserts a raw JSON setting value by key.
func (d *DB) SetSetting(ctx context.Context, key, valueJSON string) error {
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO settings (key, value_json, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;
	`, key, valueJSON, time.Now().Unix())
	return err
}
