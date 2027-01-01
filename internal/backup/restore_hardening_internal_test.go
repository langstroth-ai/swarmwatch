package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

const testSalt = "0123456789abcdef0123456789abcdef"

func mkbackup(t *testing.T) string {
	t.Helper()
	dir, _, err := Create(context.Background(), mkdb(t, "a", "b"), testSalt, filepath.Join(t.TempDir(), "b"), "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// tamper rewrites the backup's database with edit and fixes up the
// manifest, so only the database checks stand between it and the data
// directory.
func tamper(t *testing.T, dir string, edit func(db string)) {
	t.Helper()
	db := filepath.Join(dir, DBFile)
	edit(db)
	m, err := readManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.DBSHA256, m.DBBytes, err = hashFile(db); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func execDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// refused asserts that both restore -verify and restore refuse the backup
// with want, and that nothing was installed.
func refused(t *testing.T, dir string, want error) {
	t.Helper()
	ctx := context.Background()
	if _, err := Verify(ctx, dir); !errors.Is(err, want) {
		t.Errorf("verify: %v, want %v", err, want)
	}
	data := t.TempDir()
	dbPath := filepath.Join(data, "swarmwatch.db")
	if _, err := Restore(ctx, dir, dbPath, filepath.Join(data, "salt"), time.Now()); !errors.Is(err, want) {
		t.Errorf("restore: %v, want %v", err, want)
	}
	des, _ := os.ReadDir(data)
	if len(des) != 0 {
		t.Errorf("restore left %v in the data directory", des)
	}
}

func TestRestoreRefusesCorruptDatabase(t *testing.T) {
	dir := mkbackup(t)
	tamper(t, dir, func(db string) {
		b, err := os.ReadFile(db)
		if err != nil {
			t.Fatal(err)
		}
		// Garble every page but the first (the header and schema page).
		const page = 4096
		for i := 2 * page; i < len(b); i++ {
			if i%page > 100 {
				b[i] ^= 0x5a
			}
		}
		if err := os.WriteFile(db, b, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	refused(t, dir, sqlite.ErrCorrupt)
}

func TestRestoreRefusesNewerSchema(t *testing.T) {
	dir := mkbackup(t)
	tamper(t, dir, func(db string) {
		execDB(t, db, `INSERT INTO schema_migrations VALUES (99999, 0)`)
	})
	refused(t, dir, sqlite.ErrSchemaNewer)
}

func TestRestoreRefusesForeignSchema(t *testing.T) {
	for name, stmts := range map[string][]string{
		"extra table":   {`CREATE TABLE evil (x)`},
		"extra trigger": {`CREATE TRIGGER evil AFTER INSERT ON spans BEGIN DELETE FROM events; END`},
		"extra column":  {`ALTER TABLE spans ADD COLUMN evil TEXT`},
		"missing table": {`DROP TABLE ligus_turns`},
		"no migrations": {`DROP TABLE schema_migrations`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := mkbackup(t)
			tamper(t, dir, func(db string) { execDB(t, db, stmts...) })
			refused(t, dir, sqlite.ErrSchemaMismatch)
		})
	}
	t.Run("not swarmwatch", func(t *testing.T) {
		dir := mkbackup(t)
		tamper(t, dir, func(db string) {
			if err := os.Remove(db); err != nil {
				t.Fatal(err)
			}
			execDB(t, db, `CREATE TABLE notes (body TEXT)`, `INSERT INTO notes VALUES ('hi')`)
		})
		refused(t, dir, sqlite.ErrSchemaMismatch)
	})
}

func TestRestoreGoodBackupPassesChecks(t *testing.T) {
	ctx := context.Background()
	dir := mkbackup(t)
	if _, err := Verify(ctx, dir); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	dbPath, saltPath := filepath.Join(data, "swarmwatch.db"), filepath.Join(data, "salt")
	if _, err := Restore(ctx, dir, dbPath, saltPath, time.Now()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(saltPath); err != nil || strings.TrimSpace(string(b)) != testSalt {
		t.Fatalf("salt = %q, %v", b, err)
	}
	if fi, err := os.Stat(saltPath); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("salt mode: %v, %v", fi, err)
	}
	st, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	// A stale regular .tmp from an interrupted restore is replaced.
	if err := os.WriteFile(saltPath+".tmp", []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, dir, dbPath, saltPath, time.Now().Add(time.Second)); err != nil {
		t.Fatalf("restore over a stale salt .tmp: %v", err)
	}
	if _, err := os.Lstat(saltPath + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("salt .tmp left behind: %v", err)
	}
}

// The salt is written under <salt>.tmp and renamed over the salt path. A
// symlink at either name must be refused, and the file it points to left
// alone (restore runs with the data directory owner's rights).
func TestRestoreRefusesSymlinkedSalt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	ctx := context.Background()
	dir := mkbackup(t)
	for _, link := range []string{"salt", "salt.tmp"} {
		t.Run(link, func(t *testing.T) {
			data := t.TempDir()
			target := filepath.Join(t.TempDir(), "victim")
			if err := os.WriteFile(target, []byte("precious\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(data, link)); err != nil {
				t.Fatal(err)
			}
			dbPath := filepath.Join(data, "swarmwatch.db")
			_, err := Restore(ctx, dir, dbPath, filepath.Join(data, "salt"), time.Now())
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("restore with a symlinked %s: %v", link, err)
			}
			if b, _ := os.ReadFile(target); string(b) != "precious\n" {
				t.Errorf("symlink target changed: %q", b)
			}
			if fi, err := os.Lstat(filepath.Join(data, link)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("symlink replaced: %v, %v", fi, err)
			}
			if _, err := os.Stat(dbPath); err == nil {
				t.Error("a database was installed")
			}
		})
	}
}

// writeFileSync never writes through a symlink or over an existing file,
// even when the earlier checks are raced.
func TestWriteFileSyncRefusesExisting(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "f")
	if err := writeFileSync(p, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := writeFileSync(p, []byte("y")); err == nil {
		t.Error("overwrote an existing file")
	}
	if runtime.GOOS == "windows" {
		return
	}
	target := filepath.Join(d, "victim")
	if err := os.WriteFile(target, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(d, "link")); err != nil {
		t.Fatal(err)
	}
	if err := writeFileSync(filepath.Join(d, "link"), []byte("evil")); err == nil {
		t.Error("wrote through a symlink")
	}
	if b, _ := os.ReadFile(target); string(b) != "precious" {
		t.Errorf("target changed: %q", b)
	}
}

// A backup from an older binary (fewer migrations) is restorable: it is
// compared with the schema of its own migrations, and migrated on open.
func TestRestoreAcceptsOlderSchema(t *testing.T) {
	ctx := context.Background()
	dir := mkbackup(t)
	tamper(t, dir, func(db string) {
		execDB(t, db,
			`DROP INDEX ligus_edge_hints_updated`, `DROP INDEX ligus_turns_age`, `DROP INDEX ligus_proposals_age`,
			`DROP INDEX ligus_workflow_runs_age`,
			`ALTER TABLE ligus_edge_hints DROP COLUMN updated_ns`, `ALTER TABLE ligus_agents DROP COLUMN updated_ns`,
			`ALTER TABLE ligus_hosts DROP COLUMN updated_ns`, `DELETE FROM schema_migrations WHERE version = 1003`)
	})
	if _, err := Verify(ctx, dir); err != nil {
		t.Fatalf("verify an older backup: %v", err)
	}
	data := t.TempDir()
	dbPath := filepath.Join(data, "swarmwatch.db")
	if _, err := Restore(ctx, dir, dbPath, filepath.Join(data, "salt"), time.Now()); err != nil {
		t.Fatalf("restore an older backup: %v", err)
	}
	st, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
}

// A schema whose tables keep their columns but change what they accept or
// how they compare (a CHECK constraint, a COLLATE clause, a generated
// column) is not one this binary writes: the restored server would behave
// differently from the code that reads it. The edits go through
// writable_schema, the way a hand-tampered file would carry them.
func TestRestoreRefusesTamperedTableDefinitions(t *testing.T) {
	for name, newSQL := range map[string]string{
		"check":     `CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL CHECK (value <> 'x')) WITHOUT ROWID`,
		"collate":   `CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL COLLATE NOCASE) WITHOUT ROWID`,
		"generated": `CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL, evil TEXT GENERATED ALWAYS AS (upper(value)) VIRTUAL) WITHOUT ROWID`,
		"index":     ``,
	} {
		t.Run(name, func(t *testing.T) {
			dir := mkbackup(t)
			tamper(t, dir, func(db string) {
				if newSQL == "" { // an index that now ignores case
					execDB(t, db, `PRAGMA writable_schema = ON`,
						`UPDATE sqlite_master SET sql = replace(sql, '(runtime, session_id)', '(runtime COLLATE NOCASE, session_id)') WHERE name = 'spans_session'`,
						`PRAGMA writable_schema = RESET`)
					return
				}
				execDB(t, db, `PRAGMA writable_schema = ON`,
					`UPDATE sqlite_master SET sql = '`+strings.ReplaceAll(newSQL, "'", "''")+`' WHERE type = 'table' AND name = 'meta'`,
					`PRAGMA writable_schema = RESET`)
			})
			refused(t, dir, sqlite.ErrSchemaMismatch)
		})
	}
}
