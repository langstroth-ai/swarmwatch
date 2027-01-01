package ligus_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ligus"
)

const rawWorkspaceUUID = "ca1a0000-ffff-4000-8000-000000000001"

// wsHash is Ligus's id_hash of the workspace id (first 8 bytes of SHA-256, hex).
func wsHash() string { s := sha256.Sum256([]byte(rawWorkspaceUUID)); return hex.EncodeToString(s[:8]) }

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A workspace-scope coordinator lease names the raw Ligus workspace id as
// its scope id; it must be pseudonymised like the workspace itself (and
// join with it), never stored raw.
func TestWorkspaceLeaseScopeIDIsPseudonymised(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	writeLines(t, path,
		`{"attributes":{"ligus.lease.claimed_at_ms":1768046400000,"ligus.lease.epoch":2,"ligus.lease.fenced_claims":0,"ligus.lease.holder_hash":"ca1a0000beef0001","ligus.lease.lease_ms":30000,"ligus.lease.reason":"initial","ligus.lease.released":false,"ligus.lease.scope":"workspace","ligus.lease.scope_id":"`+rawWorkspaceUUID+`","ligus.workspace.id_hash":"`+wsHash()+`"},"kind":"lease","schema":"ligus.facts.v1","seq":3,"timeUnixMs":1768046400000}`,
		`{"attributes":{"ligus.signal.beat":7,"ligus.signal.epoch":2,"ligus.signal.holder_hash":"ca1a0000beef0001","ligus.signal.kind":"coordinatorHeartbeat","ligus.signal.lease_ms":30000,"ligus.signal.scope":"workspace","ligus.signal.scope_id":"`+strings.ToUpper(rawWorkspaceUUID)+`","ligus.workspace.id_hash":"`+wsHash()+`"},"kind":"guardSignal","schema":"ligus.facts.v1","seq":4,"timeUnixMs":1768046401000}`,
		`{"attributes":{"ligus.signal.epoch":3,"ligus.signal.current_epoch":4,"ligus.signal.holder_hash":"ca1a0000beef0001","ligus.signal.kind":"leaseFenced","ligus.signal.scope":"workspace","ligus.signal.scope_id":"`+rawWorkspaceUUID+`","ligus.workspace.id_hash":"`+wsHash()+`"},"kind":"guardSignal","schema":"ligus.facts.v1","seq":5,"timeUnixMs":1768046402000}`,
		`{"attributes":{"ligus.cursor":"c1.0.5.5"},"kind":"cursor","schema":"ligus.facts.v1","seq":5,"timeUnixMs":1768046402000}`,
	)
	now := ms(12, 0)
	x, rec := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range rec.batch.Events {
		if v, ok := e.Attributes[ligus.AttrCoordScopeID]; ok {
			n++
			if v != pid(wsHash()) {
				t.Errorf("%s scope id %q, want the workspace pseudonym %q", e.Name, v, pid(wsHash()))
			}
		}
	}
	if n < 3 {
		t.Errorf("only %d coordinator events", n)
	}
	scanStore(t, st.DB(), func(tbl, col, s string) {
		if strings.Contains(strings.ToLower(s), "ca1a0000") {
			t.Errorf("raw Ligus id stored in %s.%s: %.200s", tbl, col, s)
		}
	})
}

// Newer exports carry a workspace scope as scope_id_hash (Ligus's id_hash):
// it is pseudonymised as is, not hashed again, and joins with the workspace.
func TestWorkspaceLeaseScopeIDHashForm(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	h := wsHash()
	writeLines(t, path,
		`{"attributes":{"ligus.lease.claimed_at_ms":1768046400000,"ligus.lease.epoch":2,"ligus.lease.holder_hash":"ca1a0000beef0001","ligus.lease.lease_ms":30000,"ligus.lease.reason":"initial","ligus.lease.released":false,"ligus.lease.scope":"workspace","ligus.lease.scope_id_hash":"`+h+`","ligus.workspace.id_hash":"`+h+`"},"kind":"lease","schema":"ligus.facts.v1","seq":3,"timeUnixMs":1768046400000}`,
		`{"attributes":{"ligus.signal.beat":7,"ligus.signal.epoch":2,"ligus.signal.holder_hash":"ca1a0000beef0001","ligus.signal.kind":"coordinatorHeartbeat","ligus.signal.lease_ms":30000,"ligus.signal.scope":"workspace","ligus.signal.scope_id_hash":"`+h+`","ligus.workspace.id_hash":"`+h+`"},"kind":"guardSignal","schema":"ligus.facts.v1","seq":4,"timeUnixMs":1768046401000}`,
		`{"attributes":{"ligus.signal.beat":7,"ligus.signal.epoch":2,"ligus.signal.holder_hash":"ca1a0000beef0001","ligus.signal.member_hash":"ca1a0000beef0002","ligus.signal.kind":"coordinatorReceived","ligus.signal.scope":"workspace","ligus.signal.scope_id_hash":"`+h+`","ligus.workspace.id_hash":"`+h+`"},"kind":"guardSignal","schema":"ligus.facts.v1","seq":5,"timeUnixMs":1768046402000}`,
		`{"attributes":{"ligus.signal.epoch":3,"ligus.signal.current_epoch":4,"ligus.signal.holder_hash":"ca1a0000beef0001","ligus.signal.kind":"leaseFenced","ligus.signal.scope":"workspace","ligus.signal.scope_id_hash":"`+h+`","ligus.workspace.id_hash":"`+h+`"},"kind":"guardSignal","schema":"ligus.facts.v1","seq":6,"timeUnixMs":1768046403000}`,
		`{"attributes":{"ligus.cursor":"c1.0.6.6.0"},"kind":"cursor","schema":"ligus.facts.v1","seq":6,"timeUnixMs":1768046403000}`,
	)
	now := ms(12, 0)
	x, rec := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range rec.batch.Events {
		if v, ok := e.Attributes[ligus.AttrCoordScopeID]; ok {
			n++
			if v != pid(h) || v != e.Attributes[ligus.AttrWorkspace] {
				t.Errorf("%s scope id %q, want the workspace pseudonym %q", e.Name, v, pid(h))
			}
		}
	}
	if n < 4 {
		t.Errorf("only %d coordinator events: %+v", n, rec.batch.Events)
	}
}

// A guard decision's source that is not a device UUID (a phone's pid, a
// bearer caller) is an identity: it must not be stored as it came, even
// when it looks like a slug. Known literal sources and MCP server names
// (which tools.selected keeps) stay.
func TestGuardSourceIdentityIsPseudonymised(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	dec := func(seq, gate, source string) string {
		return `{"attributes":{"ligus.signal.gate":"` + gate + `","ligus.signal.kind":"guardDecision","ligus.signal.reason":"presence_required_vote","ligus.signal.source":"` + source + `","ligus.signal.subject":"nestmate","ligus.signal.verdict":"reject","ligus.workspace.id_hash":"ca1a0000ffff0001"},"kind":"guardSignal","schema":"ligus.facts.v1","seq":` + seq + `,"timeUnixMs":1768046400000}`
	}
	writeLines(t, path,
		dec("1", "presence", "ca1a0000phone-pid-alice"),
		dec("2", "sync_event", "relay"),
		dec("3", "tool_call", "worker"),
		dec("4", "presence", "bearer"),
		dec("5", "mcp_tool", "github"),
		`{"attributes":{"ligus.cursor":"c1.0.5.5"},"kind":"cursor","schema":"ligus.facts.v1","seq":5,"timeUnixMs":1768046400000}`,
	)
	now := ms(12, 0)
	x, rec := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range rec.events(ligus.EventGuardDecision) {
		got[e.Attributes[ligus.AttrGuardSource]] = true
	}
	for _, keep := range []string{"relay", "worker", "bearer", "github", pid("ca1a0000phone-pid-alice")} {
		if !got[keep] {
			t.Errorf("source %q missing from %v", keep, got)
		}
	}
	scanStore(t, st.DB(), func(tbl, col, s string) {
		if strings.Contains(strings.ToLower(s), "ca1a0000phone") {
			t.Errorf("raw phone id stored in %s.%s: %.200s", tbl, col, s)
		}
	})
}

// A cursor that isn't a Ligus cursor (or unix ms) fails the read: it would
// otherwise be saved and passed to the next export as an argument.
func TestMalformedCursorFailsTheRead(t *testing.T) {
	ctx := context.Background()
	for _, c := range []string{"--data-dir=/tmp/evil", "-x", "c1.1.2", "c1.1.2.3.4.5", "c1.-1.2.3", "c1.1.2.99999999999999999999", "", " c1.1.2.3"} {
		dir := t.TempDir()
		st := openStore(t, dir)
		path := filepath.Join(dir, "facts.jsonl")
		writeLines(t, path, `{"attributes":{"ligus.cursor":"`+c+`"},"kind":"cursor","schema":"ligus.facts.v1","seq":5,"timeUnixMs":1768046400000}`)
		now := ms(12, 0)
		x, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
		if _, err := x.Step(ctx); err == nil {
			t.Errorf("cursor %q accepted (position %+v)", c, x.Position())
		}
		if x.Position().Cursor != "" {
			t.Errorf("cursor %q saved", c)
		}
	}
	for _, c := range []string{"c1.0.0.0", "c1.3.6.55", "c1.3.6.55.2", "1768046400000"} {
		dir := t.TempDir()
		st := openStore(t, dir)
		path := filepath.Join(dir, "facts.jsonl")
		writeLines(t, path, `{"attributes":{"ligus.cursor":"`+c+`"},"kind":"cursor","schema":"ligus.facts.v1","seq":5,"timeUnixMs":1768046400000}`)
		now := ms(12, 0)
		x, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
		if _, err := x.Step(ctx); err != nil || x.Position().Cursor != c {
			t.Errorf("cursor %q: %v %+v", c, err, x.Position())
		}
	}
}

// The Ligus CLI gets no swarmwatch secrets in its environment.
func TestCommandSourceDropsSwarmwatchSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	t.Setenv("SWARMWATCH_API_TOKEN", "canary-api-token")
	t.Setenv("SWARMWATCH_INGEST_TOKEN", "canary-ingest-token")
	t.Setenv("LIGUS_DATA_DIR", "/tmp/ligus-review-data")
	dir := t.TempDir()
	envLog := filepath.Join(dir, "env")
	bin := filepath.Join(dir, "ligus")
	script := "#!/bin/sh\nenv > " + envLog + "\necho '{\"attributes\":{\"ligus.cursor\":\"c1.0.0.0\"},\"kind\":\"cursor\",\"schema\":\"ligus.facts.v1\",\"seq\":0,\"timeUnixMs\":1768046400000}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	src := &ligus.CommandSource{Bin: bin}
	if _, err := src.Read(context.Background(), ligus.Position{}, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(envLog)
	if strings.Contains(string(env), "canary-") {
		t.Errorf("swarmwatch secrets passed to ligus:\n%s", env)
	}
	if !strings.Contains(string(env), "LIGUS_DATA_DIR=/tmp/ligus-review-data") {
		t.Errorf("LIGUS_DATA_DIR not passed through")
	}
}

// The command source refuses a stored cursor that could be read as a flag.
func TestCommandSourceRefusesFlagCursor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	bin := filepath.Join(dir, "ligus")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	src := &ligus.CommandSource{Bin: bin}
	if _, err := src.Read(context.Background(), ligus.Position{Cursor: "--data-dir"}, func([]byte) error { return nil }); err == nil {
		t.Error("flag-shaped cursor accepted")
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("ligus ran with a flag-shaped cursor")
	}
}

// A facts file replaced by a longer one (rotated, re-exported) is read
// from its start, not from the old file's offset in the middle of a line.
func TestFileSourceReplacedByLongerFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	if err := os.WriteFile(path, fixture(t, "facts-export-1.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := ms(12, 0)
	x, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	// Replace it (rename over) with a different, longer export.
	tmp := filepath.Join(dir, "next.tmp")
	longer := append(append([]byte{}, fixture(t, "facts-export-2.jsonl")...), fixture(t, "facts-export-2.jsonl")...)
	if err := os.WriteFile(tmp, longer, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	n, err := x.Step(ctx)
	if err != nil {
		t.Fatalf("replaced file: %v", err)
	}
	if n != 34 || x.Position().Cursor != "c1.3.6.55" {
		t.Errorf("read %d facts, position %+v", n, x.Position())
	}
	// Appending to it continues from the offset.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.Write(fixture(t, "facts-export-2.jsonl"))
	f.Close()
	if n, err := x.Step(ctx); err != nil || n != 17 {
		t.Errorf("append: %d %v", n, err)
	}
}

// A named pipe given as (or swapped into) a source never blocks the read.
func TestSourcesRefuseFIFO(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mkfifo")
	}
	dir := t.TempDir()
	fifo := filepath.Join(dir, "facts.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := (&ligus.FileSource{Path: fifo}).Read(context.Background(), ligus.Position{}, func([]byte) error { return nil })
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("FIFO read as a facts file")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("FileSource blocked opening a FIFO")
	}
}

// A symlink in a directory source is skipped, never followed (it could
// point at any file the exporter can read).
func TestDirSourceNeverFollowsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	exports := filepath.Join(dir, "exports")
	_ = os.Mkdir(exports, 0o700)
	outside := filepath.Join(dir, "outside.jsonl")
	_ = os.WriteFile(outside, fixture(t, "facts-export-1.jsonl"), 0o600)
	if err := os.Symlink(outside, filepath.Join(exports, "0001.jsonl")); err != nil {
		t.Fatal(err)
	}
	now := ms(12, 0)
	x, _ := newExporter(t, st, &ligus.DirSource{Path: exports}, &now)
	if n, err := x.Step(ctx); err != nil || n != 0 {
		t.Errorf("symlink read: %d %v", n, err)
	}
}

// A directory whose path has glob metacharacters still reads its files.
func TestDirSourcePathWithGlobMetacharacters(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	exports := filepath.Join(dir, "exports[1]")
	if err := os.Mkdir(exports, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(exports, "0001.jsonl"), fixture(t, "facts-export-1.jsonl"), 0o600)
	now := ms(12, 0)
	x, _ := newExporter(t, st, &ligus.DirSource{Path: exports}, &now)
	if n, err := x.Step(ctx); err != nil || n != 16 {
		t.Errorf("read %d facts, %v", n, err)
	}
}

// An over-long line and a deeply nested one fail the read (closed), they
// are never committed.
func TestHugeAndDeepLinesFailClosed(t *testing.T) {
	ctx := context.Background()
	for name, line := range map[string]string{
		"long": `{"schema":"ligus.facts.v1","kind":"turn","attributes":{"x":"` + strings.Repeat("a", 2<<20) + `"}}`,
		"deep": `{"schema":"ligus.facts.v1","kind":"turn","attributes":{"x":` + strings.Repeat("[", 200000) + strings.Repeat("]", 200000) + `}}`,
	} {
		dir := t.TempDir()
		st := openStore(t, dir)
		path := filepath.Join(dir, "facts.jsonl")
		writeLines(t, path, line, `{"attributes":{"ligus.cursor":"c1.0.0.1"},"kind":"cursor","schema":"ligus.facts.v1","seq":1,"timeUnixMs":1768046400000}`)
		now := ms(12, 0)
		x, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
		if _, err := x.Step(ctx); err == nil || x.Position() != (ligus.Position{}) {
			t.Errorf("%s line: %v %+v", name, err, x.Position())
		}
	}
}

// A fact stamped far in the future (a skewed clock, or a hostile export)
// must not move the mapper's notion of "latest": retention is measured from
// it, so one such line would prune every finished turn and decided
// proposal from the fold state, and the next export that mentions them
// re-creates them and emits their lifecycle events a second time.
func TestFutureFactTimeDoesNotPruneState(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	reply := `{"attributes":{"ligus.agent.key":"ca1a0000-0000-4000-8000-0000000000a1","ligus.chat.id":"c0000000-0000-4000-8000-000000000001","ligus.message.kind":"message","ligus.message.role":"agent","ligus.runtime.id":"claude-code","ligus.turn.created_at_ms":1768045800000,"ligus.turn.id":"20000000-0000-4000-8000-000000000001","ligus.turn.output_bytes":120,"ligus.turn.streaming":false,"ligus.turn.tool_calls":2,"ligus.turn.trigger_role":"user","ligus.workspace.id_hash":"ca1a0000ffff0001"},"kind":"reply","schema":"ligus.facts.v1","seq":40,"timeUnixMs":1768046400000}`
	future := `{"attributes":{},"kind":"somethingNew","schema":"ligus.facts.v1","seq":41,"timeUnixMs":7258118400000}`
	writeLines(t, path, reply, future)
	now := ms(10, 30)
	x, rec := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	ctx := context.Background()
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	// The same reply again (a later export re-states it).
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(reply + "\n")
	f.Close()
	now = ms(10, 31)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(rec.events(ligus.EventTurnClaimed)); n != 1 {
		t.Fatalf("turn claimed %d times, want 1 (state pruned by a future-dated fact)", n)
	}
}
