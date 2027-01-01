package normalize_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func replayInto(t *testing.T, fixtures ...string) *sqlite.Store {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)
	for _, f := range fixtures {
		if err := ingest.ReplayFile(ctx, testfixtures.OTLP(f), p); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	return st
}

// Every WS1 fixture replays through the full pipeline, twice (idempotent).
func TestWS1FixturesReplay(t *testing.T) {
	for _, f := range []string{
		testfixtures.ClaudeCodeAPIError, testfixtures.ClaudeCodeNestedSubagents, testfixtures.ClaudeCodeTracesOff,
		testfixtures.CopilotSingleTurn, testfixtures.CodexSingleTurn, testfixtures.CodexModelNotFound, testfixtures.CodexSubagent,
		testfixtures.ClaudeCodeRefusalSynthetic, testfixtures.CopilotErrorsSynthetic, testfixtures.GeminiSessionSynthetic,
		testfixtures.BedrockAccountSynthetic, testfixtures.AgyReadFile,
	} {
		t.Run(f, func(t *testing.T) {
			st := replayInto(t, f, f)
			roots, err := st.ListRuns(context.Background(), store.RunFilter{RootsOnly: true})
			if err != nil || len(roots) == 0 {
				t.Fatalf("roots = %d, %v", len(roots), err)
			}
		})
	}
}

// The nested capture assembles into main -> subagent -> sub-subagent.
func TestNestedSubagentTree(t *testing.T) {
	ctx := context.Background()
	st := replayInto(t, testfixtures.ClaudeCodeNestedSubagents)
	roots, err := st.ListRuns(ctx, store.RunFilter{RootsOnly: true})
	if err != nil || len(roots) != 1 {
		t.Fatalf("roots = %+v, %v", roots, err)
	}
	tree, err := st.Tree(ctx, roots[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Runs) != 3 || len(tree.Edges) != 2 {
		t.Fatalf("tree: %d runs, %d edges; want 3 and 2", len(tree.Runs), len(tree.Edges))
	}
	depth := map[string]int{roots[0].ID: 0}
	for i := 0; i < 2; i++ {
		for _, e := range tree.Edges {
			if d, ok := depth[e.From]; ok {
				depth[e.To] = d + 1
			}
			if e.Evidence != model.EvidenceTrace && e.Evidence != model.EvidenceExplicit {
				t.Errorf("edge %s->%s evidence %s, want trace or explicit", e.From, e.To, e.Evidence)
			}
		}
	}
	maxDepth := 0
	for _, d := range depth {
		maxDepth = max(maxDepth, d)
	}
	if maxDepth != 2 {
		t.Errorf("tree depth = %d, want 2 (nested subagent under subagent)", maxDepth)
	}
}

// Event outcomes survive the store round trip the assembler reads from.
func TestEventOutcomePersisted(t *testing.T) {
	ctx := context.Background()
	st := replayInto(t, testfixtures.ClaudeCodeAPIError)
	b := testfixtures.Load(t, testfixtures.ClaudeCodeAPIError)
	ev := eventNamed(t, b, "claude_code.api_error")[0]
	_, events, _, err := st.SessionRecords(ctx, store.SessionRef{Runtime: model.RuntimeClaudeCode, SessionID: ev.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range events {
		if e.Name == "claude_code.api_error" {
			found = true
			if e.Outcome != model.OutcomeError || e.Attributes[model.ErrorTypeAttr] != "401" {
				t.Errorf("stored api_error outcome %q attrs %v", e.Outcome, e.Attributes)
			}
			if _, ok := e.Attributes["error"]; ok {
				t.Error("free-text error stored")
			}
		}
	}
	if !found {
		t.Fatal("api_error not stored")
	}
}

// ADR 0005: a Bedrock caller's cloud account becomes a hashed billing
// account; the raw account id is in no stored row.
func TestBedrockAccountNeverStoredRaw(t *testing.T) {
	st := replayInto(t, testfixtures.BedrockAccountSynthetic)
	accts, err := st.BillingAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(accts) != 1 || accts[0].Provider != "aws-bedrock" || accts[0].Identifiers[0].Type != "aws.account_id" {
		t.Fatalf("accounts = %+v", accts)
	}
	grep(t, st.DB(), "111122223333")
}

// Identity and content never reach the store from the new runtimes'
// fixtures (Codex sends user.email and user.account_id on every record;
// the sanitised fixture keeps the pseudo ids and the redacted content
// markers).
func TestNewRuntimesContentDropped(t *testing.T) {
	st := replayInto(t, testfixtures.CodexSingleTurn, testfixtures.CodexSubagent, testfixtures.GeminiSessionSynthetic, testfixtures.CopilotErrorsSynthetic)
	grep(t, st.DB(), "<REDACTED>", "[REDACTED]", "Quota exceeded", "0f1e2d3c4b5a69788796a5b4c3d2e1f0")
}

func grep(t *testing.T, db *sql.DB, needles ...string) {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	for _, tbl := range tables {
		r, err := db.Query(`SELECT * FROM ` + tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := r.Columns()
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				s, _ := v.(string)
				for _, n := range needles {
					if strings.Contains(s, n) {
						t.Errorf("%s.%s contains %q", tbl, cols[i], n)
					}
				}
			}
		}
		r.Close()
	}
}

// An agy run through swarmwatch wrap looks like any other runtime's: one
// run, one turn, two model calls with usage by type, one tool call, and
// wrap's exit record does not add a run.
func TestAgyWrappedRun(t *testing.T) {
	ctx := context.Background()
	st := replayInto(t, testfixtures.AgyReadFile)
	roots, err := st.ListRuns(ctx, store.RunFilter{RootsOnly: true})
	if err != nil || len(roots) != 1 {
		t.Fatalf("roots = %+v, %v", roots, err)
	}
	r := roots[0].Run
	if r.Runtime != model.RuntimeAgy || r.Status != model.RunDone || r.Turns != 1 || r.ToolCalls != 1 {
		t.Errorf("run %+v", r)
	}
	if u := r.Usage; u.InputTokens != 18313 || u.CacheReadTokens != 14002 || u.OutputTokens != 137 || u.ReasoningTokens != 91 {
		t.Errorf("usage %+v", u)
	}
	turns, err := st.Turns(ctx, store.TurnFilter{RunID: r.ID})
	if err != nil || len(turns) != 1 || turns[0].ModelCalls != 2 || turns[0].ToolCalls != 1 || turns[0].Outcome != model.OutcomeSuccess {
		t.Errorf("turns %+v %v", turns, err)
	}
}
