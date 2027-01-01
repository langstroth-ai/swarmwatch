package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/datadir"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func runIDs(t *testing.T, dbPath string) []string {
	t.Helper()
	st, err := sqlite.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs, err := st.ListRuns(context.Background(), store.RunFilter{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	return ids
}

// The restore drill: replay real fixtures into a data directory, back it
// up, lose the directory, restore into a fresh one and get the same runs
// and the same salt.
func TestBackupRestoreDrill(t *testing.T) {
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "data")
	db := filepath.Join(src, "swarmwatch.db")
	fixtures, _ := filepath.Glob("../../testdata/otlp/claude-code-*-two-subagents.jsonl")
	if len(fixtures) == 0 {
		t.Fatal("no fixtures")
	}
	if err := runReplay(ctx, append([]string{"-data-dir", src, "-db", db}, fixtures...), io.Discard); err != nil {
		t.Fatal(err)
	}
	want := runIDs(t, db)
	if len(want) == 0 {
		t.Fatal("replay produced no runs")
	}
	backups := filepath.Join(t.TempDir(), "backups")
	var out strings.Builder
	if err := runBackup(ctx, []string{"-data-dir", src, "-out", backups, "-keep", "3"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := runRestore(ctx, []string{"-from", backups, "-verify"}, io.Discard); err != nil {
		t.Fatalf("verify: %v", err)
	}
	salt, _ := os.ReadFile(filepath.Join(src, "salt"))
	if err := os.RemoveAll(src); err != nil { // the volume is gone
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "fresh")
	if err := runRestore(ctx, []string{"-from", backups, "-data-dir", dst}, io.Discard); err != nil {
		t.Fatal(err)
	}
	got := runIDs(t, filepath.Join(dst, "swarmwatch.db"))
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("restored runs %v, want %v", got, want)
	}
	if s2, _ := os.ReadFile(filepath.Join(dst, "salt")); string(s2) != string(salt) {
		t.Fatal("salt not restored")
	}
	// -once makes an init container's restore happen once per id.
	if err := runRestore(ctx, []string{"-from", backups, "-data-dir", dst, "-force", "-once", "r1"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	var again strings.Builder
	if err := runRestore(ctx, []string{"-from", backups, "-data-dir", dst, "-force", "-once", "r1"}, &again); err != nil ||
		!strings.Contains(again.String(), "skipping") {
		t.Fatalf("second -once restore: %v %q", err, again.String())
	}
	// A second restore needs -force; a running server blocks it.
	if err := runRestore(ctx, []string{"-from", backups, "-data-dir", dst}, io.Discard); err == nil {
		t.Fatal("restore over an existing database without -force")
	}
	lock, err := datadir.Acquire(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := runRestore(ctx, []string{"-from", backups, "-data-dir", dst, "-force"}, io.Discard); !errors.Is(err, datadir.ErrLocked) {
		t.Fatalf("restore under a running server: %v, want ErrLocked", err)
	}
}

// A backup never invents a salt: hashes without their salt are useless.
func TestBackupNeedsExistingSalt(t *testing.T) {
	dir := t.TempDir()
	if err := runBackup(context.Background(), []string{"-data-dir", dir, "-out", t.TempDir()}, io.Discard); err == nil {
		t.Fatal("backup without a salt")
	}
	if _, err := os.Stat(filepath.Join(dir, "salt")); err == nil {
		t.Fatal("backup created a salt")
	}
}
