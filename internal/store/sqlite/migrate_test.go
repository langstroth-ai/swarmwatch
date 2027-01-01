package sqlite_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func openClose(t *testing.T, p string) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
}

// An older binary must not open a database a newer one has migrated: it
// would write rows the newer schema doesn't expect, or miss columns.
func TestDowngradeGuard(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sw.db")
	st, err := sqlite.Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO schema_migrations VALUES (99999, 0)`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	_, err = sqlite.Open(context.Background(), p)
	if !errors.Is(err, sqlite.ErrSchemaNewer) {
		t.Fatalf("open newer schema: %v, want ErrSchemaNewer", err)
	}
	if !strings.Contains(err.Error(), "99999") {
		t.Errorf("message does not name the unknown version: %v", err)
	}
}

// Pending migrations on an existing database run only after a snapshot of
// it is written next to it.
func TestPreMigrationBackup(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sw.db")
	st, err := sqlite.Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	// Make it look like a database from before migration 1001.
	if _, err := st.DB().Exec(`DROP TABLE meta; DELETE FROM schema_migrations WHERE version = 1001`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	openClose(t, p)
	baks, _ := filepath.Glob(p + ".pre-migrate-*")
	if len(baks) != 1 {
		t.Fatalf("pre-migration backups: %v", baks)
	}
	vs, err := sqlite.SchemaVersions(context.Background(), baks[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if v == 1001 {
			t.Fatal("the backup was taken after migrating")
		}
	}
	// Nothing pending: no new backup.
	openClose(t, p)
	if baks2, _ := filepath.Glob(p + ".pre-migrate-*"); len(baks2) != 1 {
		t.Fatalf("backup without pending migrations: %v", baks2)
	}
	// A fresh database has nothing to protect.
	openClose(t, filepath.Join(dir, "fresh.db"))
	if baks3, _ := filepath.Glob(filepath.Join(dir, "fresh.db.pre-migrate-*")); len(baks3) != 0 {
		t.Fatal("backup of a fresh database")
	}
}

// A damaged file is found at start, not by the first unlucky query.
func TestCorruptDatabaseRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sw.db")
	openClose(t, p)
	fi, _ := os.Stat(p)
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	junk := []byte(strings.Repeat("\xde\xad\xbe\xef", 1024))
	for off := int64(4096); off < fi.Size(); off += 4096 * 3 {
		if _, err := f.WriteAt(junk, off); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	if _, err := sqlite.Open(context.Background(), p); !errors.Is(err, sqlite.ErrCorrupt) {
		t.Fatalf("open corrupt: %v, want ErrCorrupt", err)
	}
}
