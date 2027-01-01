package pipeline_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func rootIDs(t *testing.T, st *sqlite.Store) map[string]int {
	t.Helper()
	runs, err := st.ListRuns(context.Background(), store.RunFilter{RootsOnly: true, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, r := range runs {
		out[r.ID] = r.Descendants
	}
	return out
}

// A crash after records are stored but before they are assembled (the
// debounce window) loses nothing: the next start reassembles every session
// with pending records.
func TestCrashBetweenStoreAndAssemble(t *testing.T) {
	ctx := context.Background()
	fixture := testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents)

	// The reference: the same data assembled normally.
	ref, refSt := newPipeline(t)
	if err := ingest.ReplayFile(ctx, fixture, ref); err != nil {
		t.Fatal(err)
	}
	want := rootIDs(t, refSt)
	if len(want) == 0 {
		t.Fatal("reference has no runs")
	}

	path := filepath.Join(t.TempDir(), "sw.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)
	p.Debounce = time.Hour // stored, only marked dirty in memory
	if err := ingest.ReplayFile(ctx, fixture, p); err != nil {
		t.Fatal(err)
	}
	if p.Pending() == 0 {
		t.Fatal("nothing pending before the crash")
	}
	st.Close() // the process dies: the in-memory dirty set is gone

	st2, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if got := rootIDs(t, st2); len(got) != 0 {
		t.Fatalf("runs before recovery: %v", got)
	}
	p2 := pipeline.New(st2, redact.Policy{Salt: "test"}, nil)
	n, err := p2.Recover(ctx)
	if err != nil || n == 0 {
		t.Fatalf("recover: %d sessions, %v", n, err)
	}
	got := rootIDs(t, st2)
	if len(got) != len(want) {
		t.Fatalf("recovered roots %v, want %v", got, want)
	}
	for id, d := range want {
		if got[id] != d {
			t.Errorf("root %s: %d descendants, want %d", id, got[id], d)
		}
	}
	if left, _ := st2.PendingSessions(ctx); len(left) != 0 {
		t.Fatalf("still pending after recovery: %v", left)
	}
	// Idempotent: recovering again changes nothing.
	if n, err := p2.Recover(ctx); err != nil || n != 0 {
		t.Fatalf("second recover: %d, %v", n, err)
	}
}

// A write that lands while its session is being assembled keeps the
// session pending: the mark is cleared only for the generation assembled.
func TestPendingSurvivesConcurrentWrite(t *testing.T) {
	ctx := context.Background()
	_, st := newPipeline(t)
	ref := store.SessionRef{Runtime: "claude-code", SessionID: "s1"}
	if err := st.MarkPending(ctx, []store.SessionRef{ref}); err != nil {
		t.Fatal(err)
	}
	seq, err := st.PendingSeq(ctx, ref)
	if err != nil || seq == 0 {
		t.Fatalf("seq %d %v", seq, err)
	}
	if err := st.MarkPending(ctx, []store.SessionRef{ref}); err != nil { // the concurrent write
		t.Fatal(err)
	}
	if err := st.ClearPending(ctx, ref, seq); err != nil {
		t.Fatal(err)
	}
	if left, _ := st.PendingSessions(ctx); len(left) != 1 {
		t.Fatalf("pending = %v, want the session still pending", left)
	}
}
