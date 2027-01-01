package sqlite

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrSaltChanged is returned by CheckSalt when the database was written
// under a different install salt.
var ErrSaltChanged = errors.New("the install salt differs from the one this database was written with: identity hashes would no longer join " +
	"(restore the original salt file or salt Secret, or start with -allow-salt-change to accept new hashes from now on)")

// saltCheck is a value derived from the salt that does not reveal it.
func saltCheck(salt string) string {
	m := hmac.New(sha256.New, []byte(salt))
	m.Write([]byte("swarmwatch salt check v1"))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// CheckSalt records the salt's check value on first use and afterwards
// refuses a different salt unless allowChange.
func (s *Store) CheckSalt(ctx context.Context, salt string, allowChange bool) error {
	want := saltCheck(salt)
	got, err := s.Meta(ctx, "salt_check")
	if err != nil {
		return err
	}
	if got == want {
		return nil
	}
	if got != "" && !allowChange {
		return ErrSaltChanged
	}
	return s.SetMeta(ctx, "salt_check", want)
}

// Meta returns a meta value ("" when unset).
func (s *Store) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("meta %s: %w", key, err)
	}
	return v, nil
}

// SetMeta sets a meta value.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Checkpoint copies the WAL into the database and truncates it, so a clean
// shutdown leaves a self-contained file (and a fast next open).
func (s *Store) Checkpoint(ctx context.Context) error {
	if s.path == ":memory:" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

// ErrSaltMismatch is returned by CheckSaltAt for a salt the database was
// not written with.
var ErrSaltMismatch = errors.New("the salt does not match the one this database was written with")

// CheckSaltAt checks salt against the check value recorded in the database
// file at path, read-only. A database without a recorded value passes.
func CheckSaltAt(ctx context.Context, path, salt string) error {
	db, err := openRO(path)
	if err != nil {
		return err
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	var got string
	err = db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'salt_check'`).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if got != saltCheck(salt) {
		return ErrSaltMismatch
	}
	return nil
}

// MetaDataset is the meta key that marks a database holding fixture or
// demo data only (DatasetFixture, DatasetDemo); real databases leave it
// unset. serve keeps such data whole (no age-based pruning), and a demo
// database shows the demo ribbon in the UI.
const MetaDataset = "dataset"

// Dataset values for MetaDataset.
const (
	DatasetFixture = "fixture" // created by swarmwatch replay
	DatasetDemo    = "demo"    // created by swarmwatch demo
)

// ReadMetaReadOnly returns a meta value of the database at path without
// migrating or writing it ("" when unset, or when the database has no meta
// table yet). It opens the file read-only.
func ReadMetaReadOnly(ctx context.Context, path, key string) (string, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)")
	if err != nil {
		return "", err
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'`).Scan(&n); err != nil {
		return "", err
	}
	if n == 0 {
		return "", nil
	}
	var v string
	err = db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}
