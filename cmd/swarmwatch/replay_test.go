package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Replays use the per-install salt (created once) unless -fixture is set.
func TestReplayPolicySalt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	p1, err := replayPolicy(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if p1.Salt == "" {
		t.Fatal("replay must hash with the install salt")
	}
	if fi, err := os.Stat(filepath.Join(dir, "salt")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("salt file: %v, %v", fi, err)
	}
	p2, err := replayPolicy(dir, false)
	if err != nil || p2.Salt != p1.Salt {
		t.Fatalf("second replay salt %q, want %q (%v)", p2.Salt, p1.Salt, err)
	}
	unused := filepath.Join(t.TempDir(), "unused")
	pf, err := replayPolicy(unused, true)
	if err != nil || pf.Salt != "" {
		t.Fatalf("-fixture policy = %+v, %v; want empty salt", pf, err)
	}
	if _, err := os.Stat(unused); err == nil {
		t.Error("-fixture must not create a data dir")
	}
}
