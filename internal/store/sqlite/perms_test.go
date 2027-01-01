//go:build unix

package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/datadir"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// The database, its WAL and shared memory are owner-only, whatever the
// umask, and an existing world-readable database is tightened on open.
func TestDatabaseFilesArePrivate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db := filepath.Join(dir, "swarmwatch.db")
	st, err := sqlite.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, "k", "v"); err != nil { // makes the WAL exist
		t.Fatal(err)
	}
	for _, p := range []string{db, db + "-wal", db + "-shm"} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", filepath.Base(p), fi.Mode().Perm())
		}
	}
	st.Close()
	if err := os.Chmod(db, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = sqlite.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if fi, _ := os.Stat(db); fi.Mode().Perm() != 0o600 {
		t.Errorf("existing database: mode %v, want 0600", fi.Mode().Perm())
	}

	open := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if changed, err := datadir.Tighten(open); err != nil || !changed {
		t.Fatalf("tighten: %v %v", changed, err)
	}
	if fi, _ := os.Stat(open); fi.Mode().Perm() != 0o700 {
		t.Errorf("data dir: mode %v, want 0700", fi.Mode().Perm())
	}
}
