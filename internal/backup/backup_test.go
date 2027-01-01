package backup_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/backup"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

const salt = "0123456789abcdef0123456789abcdef"

func liveDB(t *testing.T) (*sqlite.Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "swarmwatch.db")
	st, err := sqlite.Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, p
}

func span(id string) model.Batch {
	now := time.Now()
	return model.Batch{Spans: []model.Span{{TraceID: "t1", SpanID: id, Name: "s", Runtime: "claude-code", SessionID: "sess",
		Start: now, End: now.Add(time.Second)}}}
}

func count(t *testing.T, path string) int {
	t.Helper()
	st, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM spans`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A backup of a live database (the server still open, with uncheckpointed
// WAL) holds every committed row, verifies, and restores.
func TestBackupLiveAndRestore(t *testing.T) {
	ctx := context.Background()
	st, p := liveDB(t)
	for _, id := range []string{"a", "b", "c"} {
		if _, err := st.WriteBatch(ctx, span(id)); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "backups")
	dir, m, err := backup.Create(ctx, p, salt, out, "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Schema) == 0 || m.DBSHA256 == "" {
		t.Fatalf("manifest %+v", m)
	}
	if _, err := backup.Verify(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := st.WriteBatch(ctx, span("d")); err != nil { // after the backup
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "data", "swarmwatch.db")
	saltPath := filepath.Join(filepath.Dir(target), "salt")
	if _, err := backup.Restore(ctx, dir, target, saltPath, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, target); n != 3 {
		t.Fatalf("restored %d spans, want 3", n)
	}
	if b, _ := os.ReadFile(saltPath); strings.TrimSpace(string(b)) != salt {
		t.Fatalf("salt not restored: %q", b)
	}
}

// A damaged backup is refused before anything is moved.
func TestRestoreRefusesDamagedBackup(t *testing.T) {
	ctx := context.Background()
	st, p := liveDB(t)
	if _, err := st.WriteBatch(ctx, span("a")); err != nil {
		t.Fatal(err)
	}
	dir, _, err := backup.Create(ctx, p, salt, t.TempDir(), "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, backup.DBFile), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("garbage!"), 4096); err != nil {
		t.Fatal(err)
	}
	f.Close()
	target := filepath.Join(t.TempDir(), "swarmwatch.db")
	if err := os.WriteFile(target, []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Restore(ctx, dir, target, "", time.Now()); err == nil {
		t.Fatal("damaged backup restored")
	}
	if b, _ := os.ReadFile(target); string(b) != "current" {
		t.Fatal("the current database was touched by a refused restore")
	}
}

// Restore moves the current database (and its WAL) aside, never deletes it.
func TestRestoreKeepsCurrentAside(t *testing.T) {
	ctx := context.Background()
	st, p := liveDB(t)
	if _, err := st.WriteBatch(ctx, span("a")); err != nil {
		t.Fatal(err)
	}
	dir, _, err := backup.Create(ctx, p, salt, t.TempDir(), "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "swarmwatch.db")
	for _, s := range []string{"", "-wal"} {
		if err := os.WriteFile(target+s, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	aside, err := backup.Restore(ctx, dir, target, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(aside) != 2 {
		t.Fatalf("aside = %v", aside)
	}
	if _, err := os.Stat(target + "-wal"); err == nil {
		t.Fatal("stale WAL left next to the restored database")
	}
}

// The runner keeps the newest N and measures the interval from the newest
// backup on disk, so restarts don't reset the schedule.
func TestRunnerPrunesAndResumesSchedule(t *testing.T) {
	ctx := context.Background()
	_, p := liveDB(t)
	out := t.TempDir()
	r := &backup.Runner{DBPath: p, Salt: salt, Dir: out, Interval: time.Hour, Keep: 2}
	base := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	for i := range 4 {
		if _, err := r.Once(ctx, base.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	es, err := backup.List(out)
	if err != nil || len(es) != 2 {
		t.Fatalf("kept %d backups (%v), want 2", len(es), err)
	}
	r2 := &backup.Runner{DBPath: p, Salt: salt, Dir: out, Interval: time.Hour, Keep: 2}
	r2.Init()
	if !r2.Last().Equal(base.Add(3 * time.Hour)) {
		t.Fatalf("last = %v", r2.Last())
	}
	if r2.Due(base.Add(3*time.Hour + 30*time.Minute)) {
		t.Fatal("due before the interval passed")
	}
	if !r2.Due(base.Add(4 * time.Hour)) {
		t.Fatal("not due after the interval")
	}
}

// A stopped server's database (no -wal or -shm next to it) backs up too.
func TestBackupClosedDatabase(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "swarmwatch.db")
	st, err := sqlite.Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.WriteBatch(ctx, span("a")); err != nil {
		t.Fatal(err)
	}
	st.Close()
	dir, _, err := backup.Create(ctx, p, salt, t.TempDir(), "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, filepath.Join(dir, backup.DBFile)); n != 1 {
		t.Fatalf("%d spans", n)
	}
}
