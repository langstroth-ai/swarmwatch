package pipeline_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func newPipeline(t *testing.T) (*pipeline.Pipeline, *sqlite.Store) {
	t.Helper()
	return newPipelineAt(t, ":memory:")
}

func newPipelineAt(t testing.TB, path string) (*pipeline.Pipeline, *sqlite.Store) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return pipeline.New(st, redact.Policy{Salt: "test"}, nil), st
}

// Phase-0 acceptance: fixtures replay into SQLite; replay is idempotent.
func TestReplayFixturesIntoSQLite(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		fixture  string
		children int
	}{
		{testfixtures.ClaudeCodeTwoSubagents, 2},
		{testfixtures.CopilotTaskSubagent, 1},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			p, st := newPipeline(t)
			for i := 0; i < 2; i++ { // second replay must change nothing
				if err := ingest.ReplayFile(ctx, testfixtures.OTLP(tc.fixture), p); err != nil {
					t.Fatal(err)
				}
				roots, err := st.ListRuns(ctx, store.RunFilter{RootsOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				if len(roots) != 1 {
					t.Fatalf("pass %d: roots = %d, want 1", i, len(roots))
				}
				if roots[0].Descendants != tc.children {
					t.Errorf("pass %d: descendants = %d, want %d", i, roots[0].Descendants, tc.children)
				}
				tree, err := st.Tree(ctx, roots[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(tree.Runs) != tc.children+1 || len(tree.Edges) != tc.children {
					t.Errorf("pass %d: tree has %d runs / %d edges", i, len(tree.Runs), len(tree.Edges))
				}
				spans, err := st.RunSpans(ctx, roots[0].ID)
				if err != nil || len(spans) == 0 {
					t.Errorf("root run spans: %d, %v", len(spans), err)
				}
			}
		})
	}
}

// Phase-1 acceptance 7: with content capture off, no stored row contains a
// prompt string, identities are hashed, and raw provider billing
// identifiers (ADR 0005) never reach the store.
func TestContentNeverStored(t *testing.T) {
	const secret = "SECRET-PROMPT-7f3a"
	const email = "someone@example.com"
	const org = "ORG-RAW-5d1c9e"
	const awsAccount = "ACCT-RAW-110022"
	p, st := newPipeline(t)
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "github-copilot")
	sp := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{1})
	sp.SetSpanID(pcommon.SpanID{1})
	sp.SetName("invoke_agent")
	now := time.Now()
	sp.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
	sp.SetEndTimestamp(pcommon.NewTimestampFromTime(now.Add(time.Second)))
	a := sp.Attributes()
	a.PutStr("gen_ai.operation.name", "invoke_agent")
	a.PutStr("gen_ai.conversation.id", "s1")
	a.PutStr("gen_ai.input.messages", `[{"role":"user","content":"`+secret+`"}]`)
	a.PutStr("user_prompt", secret)
	a.PutStr("user.email", email)
	a.PutStr("organization.id", org) // not mapped for Copilot: dropped
	a.PutStr("cloud.account.id", awsAccount)
	// Claude Code sends organization.id on every record: hashed into a
	// billing account.
	crs := td.ResourceSpans().AppendEmpty()
	crs.Resource().Attributes().PutStr("service.name", "claude-code")
	crs.Resource().Attributes().PutStr("organization.id", org)
	csp := crs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	csp.SetTraceID(pcommon.TraceID{2})
	csp.SetSpanID(pcommon.SpanID{2})
	csp.SetName("claude_code.interaction")
	csp.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
	csp.SetEndTimestamp(pcommon.NewTimestampFromTime(now.Add(time.Second)))
	csp.Attributes().PutStr("span.type", "interaction")
	csp.Attributes().PutStr("session.id", "s2")
	if err := p.ConsumeTraces(context.Background(), td); err != nil {
		t.Fatal(err)
	}
	grepDB(t, st.DB(), secret, email, org, awsAccount)

	accts, err := st.BillingAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(accts) != 1 || accts[0].Provider != "anthropic" || len(accts[0].Identifiers) != 1 {
		t.Fatalf("billing accounts = %+v, want one anthropic account", accts)
	}
}

// ADR 0005: a billing account is discovered unlabelled, keeps its label
// across later sightings, and ledger rows link to it.
func TestBillingAccountDiscoveryAndLedgerLink(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	if err := ingest.ReplayFile(ctx, testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents), p); err != nil {
		t.Fatal(err)
	}
	// Fixtures are sanitised (no organization.id), so write one directly.
	org := "11111111-2222-4333-8444-555555555555"
	span := func(id byte, start time.Time) model.Span {
		return model.Span{TraceID: "t", SpanID: string(rune('a' + id)), Name: "x", Kind: model.KindOther,
			Runtime: model.RuntimeClaudeCode, SessionID: "s", Start: start, End: start,
			Attributes: map[string]string{"organization.id": org}}
	}
	t0 := time.Unix(1_000, 0)
	if err := p.Write(ctx, model.Batch{Spans: []model.Span{span(0, t0)}}); err != nil {
		t.Fatal(err)
	}
	accts, err := st.BillingAccounts(ctx)
	if err != nil || len(accts) != 1 {
		t.Fatalf("accounts = %+v, %v", accts, err)
	}
	a := accts[0]
	if a.Label != "" || a.Kind != model.BillingKindUnknown {
		t.Errorf("new account should be unlabelled/unknown: %+v", a)
	}
	want := redact.BillingAccountID(p.Policy.BillingHash("anthropic", "anthropic.organization_id", org))
	if a.ID != want {
		t.Errorf("account id = %s, want %s", a.ID, want)
	}
	if err := st.LabelBillingAccount(ctx, a.ID, "Work Team API"); err != nil {
		t.Fatal(err)
	}
	if err := st.LabelBillingAccount(ctx, "ba_missing", "x"); err == nil {
		t.Error("labelling an unknown account should fail")
	}
	t1 := t0.Add(time.Hour)
	if err := p.Write(ctx, model.Batch{Spans: []model.Span{span(1, t1)}}); err != nil {
		t.Fatal(err)
	}
	accts, _ = st.BillingAccounts(ctx)
	if len(accts) != 1 || accts[0].Label != "Work Team API" || !accts[0].LastSeen.Equal(t1) || !accts[0].FirstSeen.Equal(t0) {
		t.Fatalf("after re-sighting: %+v", accts)
	}
	spans, err := st.RunSpans(ctx, mustRunOf(t, st, "s"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range spans {
		if sp.Attributes[model.BillingAccountAttr] != want {
			t.Errorf("span %s not linked: %v", sp.SpanID, sp.Attributes)
		}
	}
	rec := model.CostRecord{ID: "c1", SubjectKind: "turn", SubjectID: "x", BillingModel: model.BillingMetered,
		Unit: "tokens", Source: "test", Start: t0, End: t1, BillingAccountID: want}
	if err := st.AppendCost(ctx, []model.CostRecord{rec}); err != nil {
		t.Fatal(err)
	}
	led, err := st.Ledger(ctx, "turn", "x")
	if err != nil || len(led) != 1 || led[0].BillingAccountID != want {
		t.Fatalf("ledger = %+v, %v", led, err)
	}

	// A different install key gives an unrelated account for the same org.
	other := pipeline.New(st, redact.Policy{Salt: "other-install"}, nil)
	if other.Policy.BillingHash("anthropic", "anthropic.organization_id", org) == p.Policy.BillingHash("anthropic", "anthropic.organization_id", org) {
		t.Error("different keys produced the same hash")
	}
}

func mustRunOf(t *testing.T, st *sqlite.Store, session string) string {
	t.Helper()
	runs, err := st.ListRuns(context.Background(), store.RunFilter{Runtime: model.RuntimeClaudeCode})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.SessionID == session {
			return r.ID
		}
	}
	t.Fatalf("no run for session %s", session)
	return ""
}

// grepDB fails if any text column of any table contains a needle.
func grepDB(t *testing.T, db *sql.DB, needles ...string) {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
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
			r.Scan(ptrs...)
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
