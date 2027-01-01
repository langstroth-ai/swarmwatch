package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// Identity hashes in the database are keyed by the install salt. Starting
// on an existing database with a different salt (a lost salt file, a
// Secret with the wrong value) would silently split every identity in two:
// the store refuses unless the change is explicitly allowed.
func TestSaltCheckRefusesAChangedSalt(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "sw.db")
	st, err := sqlite.Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CheckSalt(ctx, "salt-one-0123456789", false); err != nil {
		t.Fatalf("first salt: %v", err)
	}
	if err := st.CheckSalt(ctx, "salt-one-0123456789", false); err != nil {
		t.Fatalf("same salt: %v", err)
	}
	if err := st.CheckSalt(ctx, "salt-two-0123456789", false); !errors.Is(err, sqlite.ErrSaltChanged) {
		t.Fatalf("changed salt: %v, want ErrSaltChanged", err)
	}
	if err := st.CheckSalt(ctx, "salt-two-0123456789", true); err != nil {
		t.Fatalf("allowed change: %v", err)
	}
	st.Close()
	st, err = sqlite.Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CheckSalt(ctx, "salt-two-0123456789", false); err != nil {
		t.Fatalf("salt after an allowed change: %v", err)
	}
}
