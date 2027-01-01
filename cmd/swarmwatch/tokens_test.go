package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A mounted Secret directory: one file per source, ..data links skipped,
// whitespace trimmed. A bad file (empty, too short) is skipped and
// reported: emptying one source's file revokes that source, and never
// freezes the old set or turns into "no auth". A directory with no valid
// token is an error.
func TestReadTokensDir(t *testing.T) {
	const a, c = "a-tok-0123456789abcdef0123456789ab", "c-tok-0123456789abcdef0123456789ab"
	dir := t.TempDir()
	for name, body := range map[string]string{"ligus-ws-acme": a + "\n", "ci": " " + c + " ", "..data": "x"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	got, errs, err := readTokensDir(dir)
	if err != nil || len(errs) != 0 {
		t.Fatal(err, errs)
	}
	if len(got) != 2 || got["ligus-ws-acme"] != a || got["ci"] != c {
		t.Fatalf("tokens = %v", got)
	}
	for name, body := range map[string]string{"blank": "\n", "short": "abc123"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	got, errs, err = readTokensDir(dir)
	if err != nil || len(got) != 2 || len(errs) != 2 {
		t.Fatalf("bad files: tokens %v, errs %v, err %v", got, errs, err)
	}
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, "only"), []byte("\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readTokensDir(empty); err == nil {
		t.Fatal("directory without a valid token accepted")
	}
	if _, _, err := readTokensDir(t.TempDir()); err == nil {
		t.Fatal("empty directory accepted")
	}
	if _, err := readTokenFile(filepath.Join(dir, "blank")); err == nil {
		t.Fatal("blank -token-file accepted")
	}
}

// Emptying one source's token file revokes that source on the next reload;
// the other sources keep working.
func TestEmptiedTokenFileRevokesThatSource(t *testing.T) {
	const a, c = "a-tok-0123456789abcdef0123456789ab", "c-tok-0123456789abcdef0123456789ab"
	dir := t.TempDir()
	for name, body := range map[string]string{"laptop": a, "gw": c} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var applied map[string]string
	w := &tokenWatcher{Dir: dir, Apply: func(_ string, m map[string]string) error { applied = m; return nil }}
	if _, err := w.Check(); err != nil || len(applied) != 2 {
		t.Fatalf("initial: %v %v", applied, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "laptop"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.Check(); err != nil || !changed || len(applied) != 1 || applied["gw"] != c {
		t.Fatalf("after emptying laptop: changed %v, tokens %v, err %v", changed, applied, err)
	}
}

// Ingest tokens and the API write token have a minimum length.
func TestShortIngestTokenRefused(t *testing.T) {
	if _, _, err := (&tokenWatcher{Literal: "short-token"}).load(); err == nil {
		t.Error("short -token accepted")
	}
	f := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(f, []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&tokenWatcher{File: f}).load(); err == nil || !strings.Contains(err.Error(), "shorter") {
		t.Errorf("short -token-file: %v", err)
	}
}

// writeK8sSecret lays out a mounted Secret the way the kubelet does: the
// files live in a timestamped directory, ..data points at it, and each key
// is a symlink through ..data. An update writes a new directory and swaps
// ..data atomically.
func writeK8sSecret(t *testing.T, dir, gen string, kv map[string]string) {
	t.Helper()
	ts := filepath.Join(dir, "..", "tmp-"+gen)
	if err := os.MkdirAll(filepath.Join(dir, gen), 0o700); err != nil {
		t.Fatal(err)
	}
	for k, v := range kv {
		if err := os.WriteFile(filepath.Join(dir, gen, k), []byte(v), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(ts)
	if err := os.Symlink(gen, ts); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(ts, filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") && e.Type()&os.ModeSymlink != 0 {
			if _, ok := kv[e.Name()]; !ok {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	for k := range kv {
		p := filepath.Join(dir, k)
		if _, err := os.Lstat(p); err != nil {
			if err := os.Symlink(filepath.Join("..data", k), p); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The watcher picks up a Secret update (the ..data swap): a deleted key is
// revoked and a new one admitted, without a restart. A broken update (a
// blank token) keeps the previous set in force.
func TestTokenWatcherAppliesSecretUpdates(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tokens")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeK8sSecret(t, dir, "..2026_11_17_a", map[string]string{"ws-acme": "a-tok-0123456789abcdef0123456789ab", "ci": "c-tok-0123456789abcdef0123456789ab"})
	var applied []map[string]string
	w := &tokenWatcher{Dir: dir, Apply: func(_ string, m map[string]string) error {
		applied = append(applied, m)
		return nil
	}}
	if changed, err := w.Check(); err != nil || !changed {
		t.Fatalf("first check: changed=%v err=%v", changed, err)
	}
	if changed, _ := w.Check(); changed {
		t.Fatal("unchanged Secret reported as changed")
	}
	writeK8sSecret(t, dir, "..2026_11_17_b", map[string]string{"ws-acme": "a-tok-0123456789abcdef0123456789ab", "new": "n-tok-0123456789abcdef0123456789ab"})
	if changed, err := w.Check(); err != nil || !changed {
		t.Fatalf("after swap: changed=%v err=%v", changed, err)
	}
	last := applied[len(applied)-1]
	if _, ok := last["ci"]; ok || last["new"] != "n-tok-0123456789abcdef0123456789ab" || len(last) != 2 {
		t.Fatalf("applied %v, want ws-acme and new only", last)
	}
	writeK8sSecret(t, dir, "..2026_11_17_c", map[string]string{"ws-acme": "\n"})
	if _, err := w.Check(); err == nil {
		t.Fatal("blank token accepted")
	}
	if n := len(applied); n != 2 {
		t.Fatalf("a broken update was applied (%d applies)", n)
	}
}

// The shared -token-file is watched too.
func TestTokenWatcherSharedFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte("one-0123456789abcdef0123456789abcd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got string
	w := &tokenWatcher{File: f, Apply: func(tok string, _ map[string]string) error { got = tok; return nil }}
	if _, err := w.Check(); err != nil || got != "one-0123456789abcdef0123456789abcd" {
		t.Fatalf("got %q err %v", got, err)
	}
	if err := os.WriteFile(f, []byte("two-0123456789abcdef0123456789abcd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.Check(); err != nil || !changed || got != "two-0123456789abcdef0123456789abcd" {
		t.Fatalf("rotation: changed=%v got=%q err=%v", changed, got, err)
	}
}
