package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func mkdb(t *testing.T, ids ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "swarmwatch.db")
	st, err := sqlite.Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	for _, id := range ids {
		if _, err := st.WriteBatch(context.Background(), model.Batch{Spans: []model.Span{{TraceID: "t", SpanID: id, Name: "s",
			Runtime: "claude-code", SessionID: "x", Start: now, End: now}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Checkpoint(context.Background()); err != nil {
		t.Fatal(err)
	}
	return p
}

// The checksum and integrity check must cover the bytes that are
// installed. Restore verified the backup and then read it a second time to
// copy it, so a backup changed in between (a sync tool still writing, a
// remote mount, someone with write access to the backup volume) was
// installed unverified.
func TestRestoreInstallsOnlyVerifiedBytes(t *testing.T) {
	ctx := context.Background()
	src := mkdb(t, "a", "b")
	dir, _, err := Create(ctx, src, "0123456789abcdef0123456789abcdef", filepath.Join(t.TempDir(), "b"), "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other := mkdb(t, "evil")
	afterVerify = func() {
		b, err := os.ReadFile(other)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, DBFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { afterVerify = nil }()
	data := t.TempDir()
	dbPath := filepath.Join(data, "swarmwatch.db")
	if _, err := Restore(ctx, dir, dbPath, filepath.Join(data, "salt"), time.Now()); err == nil {
		t.Fatal("restore installed a backup that changed after it was verified")
	}
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("a database was installed")
	}
}

// A backup stamped in the future (the clock was wrong once) must not stop
// scheduled backups until the clock catches up.
func TestRunnerDueAfterFutureBackup(t *testing.T) {
	r := &Runner{Interval: time.Hour}
	now := time.Now()
	r.last = now.Add(365 * 24 * time.Hour)
	if !r.Due(now) {
		t.Fatal("a backup dated a year ahead stops scheduled backups for a year")
	}
}

// The salt is not covered by the manifest checksum. A damaged or swapped
// salt passed verify and restore and was only caught when serve refused to
// start (or, with -allow-salt-change, split every identity hash). The
// database records a check value of its salt: verify compares them.
func TestVerifyRefusesAWrongSalt(t *testing.T) {
	ctx := context.Background()
	const good = "0123456789abcdef0123456789abcdef"
	src := mkdb(t, "a")
	st, err := sqlite.Open(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CheckSalt(ctx, good, false); err != nil {
		t.Fatal(err)
	}
	st.Close()
	dir, _, err := Create(ctx, src, good, filepath.Join(t.TempDir(), "b"), "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(ctx, dir); err != nil {
		t.Fatalf("good backup: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, SaltFile), []byte("fedcba9876543210fedcba9876543210\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(ctx, dir); err == nil {
		t.Fatal("verify accepted a salt the database was not written with")
	}
}
