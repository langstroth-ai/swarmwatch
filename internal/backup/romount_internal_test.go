package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The chart mounts the backups volume read-only into the restore init
// container: verifying and restoring must not need to write next to the
// backup (no -wal or -shm beside it).
func TestRestoreFromReadOnlyBackup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	ctx := context.Background()
	src := mkdb(t, "a", "b")
	dir, _, err := Create(ctx, src, "0123456789abcdef0123456789abcdef", filepath.Join(t.TempDir(), "b"), "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, DBFile), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := Verify(ctx, dir); err != nil {
		t.Fatalf("verify on a read-only backup: %v", err)
	}
	data := t.TempDir()
	if _, err := Restore(ctx, dir, filepath.Join(data, "swarmwatch.db"), filepath.Join(data, "salt"), time.Now()); err != nil {
		t.Fatalf("restore from a read-only backup: %v", err)
	}
}
