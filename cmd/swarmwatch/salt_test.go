package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// A salt file that is empty after trimming (a stray newline, a truncated
// write) must never yield an empty HMAC key: every identity hash would then
// be reproducible by anyone.
func TestLoadSaltRejectsBlankOrShortSalt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "salt"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := loadSalt(dir)
	if err == nil && len(s) < 16 {
		t.Fatalf("blank salt file gave salt %q", s)
	}
	if err := os.WriteFile(filepath.Join(dir, "salt"), []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := loadSalt(dir); err == nil {
		t.Fatalf("short salt accepted: %q", s)
	}
}

// A salt from a mounted Secret (-salt-file) survives the loss of the data
// volume. It is read, never created or rewritten, and must be long enough.
func TestSaltFromFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "salt-secret")
	if err := os.WriteFile(f, []byte("0123456789abcdef0123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := resolveSalt(t.TempDir(), f)
	if err != nil || s != "0123456789abcdef0123" {
		t.Fatalf("salt %q err %v", s, err)
	}
	if err := os.WriteFile(f, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSalt(t.TempDir(), f); err == nil {
		t.Fatal("short salt file accepted")
	}
	if _, err := resolveSalt(t.TempDir(), filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing salt file accepted (a fresh salt would be generated silently)")
	}
}

// Two processes creating the salt at once end up with one salt.
func TestLoadSaltCreatesOnce(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := loadSalt(dir)
			if err != nil {
				t.Error(err)
			}
			got[i] = s
		}()
	}
	wg.Wait()
	for _, s := range got[1:] {
		if s != got[0] || len(s) < minSaltLen {
			t.Fatalf("salts differ or are short: %q", got)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".salt-*")); len(left) != 0 {
		t.Fatalf("temp salt files left behind: %q", left)
	}
}

// swarmwatch ligus reads -salt-file / SWARMWATCH_SALT_FILE like serve, and
// refuses a database written under another salt (its pseudonyms would not
// join).
func TestLigusUsesTheSaltFileAndChecksIt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	saltFile := filepath.Join(t.TempDir(), "salt")
	if err := os.WriteFile(saltFile, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	facts := testfixtures.Path("ligus", "facts-export-1.jsonl")
	var out, errb bytes.Buffer
	if code := runWith([]string{"ligus", "-data-dir", dir, "-salt-file", saltFile, "-facts", facts, "-once"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "salt")); err == nil {
		t.Error("ligus created <data-dir>/salt although -salt-file was given")
	}
	st, err := sqlite.Open(ctx, filepath.Join(dir, "swarmwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CheckSalt(ctx, "0123456789abcdef0123456789abcdef", false); err != nil {
		t.Errorf("database not marked with the salt file's salt: %v", err)
	}
	st.Close()
	other := filepath.Join(t.TempDir(), "salt")
	if err := os.WriteFile(other, []byte("fedcba9876543210fedcba9876543210\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if code := runWith([]string{"ligus", "-data-dir", dir, "-salt-file", other, "-facts", facts, "-once"}, &out, &errb); code == 0 ||
		!strings.Contains(errb.String(), "salt") {
		t.Errorf("another salt accepted: exit %d %s", code, errb.String())
	}
}
