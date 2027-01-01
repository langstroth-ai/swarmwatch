package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// openRO opens path read-only on its own connection, so a snapshot or a
// check never queues behind (or blocks) the store's single writer.
func openRO(path string) (*sql.DB, error) {
	if path == "" || path == ":memory:" {
		return nil, errors.New("an in-memory database has no file to snapshot")
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Snapshot writes a consistent, compacted copy of the database at src to
// dst with VACUUM INTO. It works on a live WAL database: the copy is one
// read transaction on a separate read-only connection. dst must not exist.
func Snapshot(ctx context.Context, src, dst string) error {
	db, err := openRO(src)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		return fmt.Errorf("vacuum into %s: %w", dst, err)
	}
	return nil
}

// SchemaVersions returns the migrations recorded in the database at path.
func SchemaVersions(ctx context.Context, path string) ([]int, error) {
	db, err := openRO(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return schemaVersions(ctx, db)
}

func schemaVersions(ctx context.Context, db *sql.DB) ([]int, error) {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ErrCorrupt is returned when SQLite's integrity check fails.
var ErrCorrupt = errors.New("database integrity check failed")

// Check runs PRAGMA quick_check (quick) or integrity_check on the database
// at path.
func Check(ctx context.Context, path string, quick bool) error {
	db, err := openRO(path)
	if err != nil {
		return err
	}
	defer db.Close()
	return check(ctx, db, quick)
}

func check(ctx context.Context, db *sql.DB, quick bool) error {
	pragma := "integrity_check"
	if quick {
		pragma = "quick_check"
	}
	rows, err := db.QueryContext(ctx, `PRAGMA `+pragma)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return err
		}
		if m != "ok" {
			msgs = append(msgs, m)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	if len(msgs) > 0 {
		if len(msgs) > 5 {
			msgs = append(msgs[:5], fmt.Sprintf("(%d more)", len(msgs)-5))
		}
		return fmt.Errorf("%w: %s", ErrCorrupt, strings.Join(msgs, "; "))
	}
	return nil
}
