package rungraph_test

import (
	"math"
	"math/rand"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func children(res rungraph.Result, parent string) []model.Edge {
	var out []model.Edge
	for _, e := range res.Edges {
		if e.From == parent && e.Kind == model.EdgeSpawn {
			out = append(out, e)
		}
	}
	return out
}

func rootRun(t *testing.T, res rungraph.Result) model.Run {
	t.Helper()
	var roots []model.Run
	for _, r := range res.Runs {
		if r.ParentID == "" {
			roots = append(roots, r)
		}
	}
	if len(roots) != 1 {
		t.Fatalf("roots = %d, want 1: %+v", len(roots), res.Runs)
	}
	return roots[0]
}

// Phase-1 acceptance 1: a Claude Code session with two subagents yields one
// root run with two spawn children whose tokens and cost add up to
// claude_code.token.usage / cost.usage within 1%.
func TestClaudeCodeTwoSubagents(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	res := rungraph.Assemble(b.Spans, b.Events)
	root := rootRun(t, res)
	kids := children(res, root.ID)
	if len(kids) != 2 {
		t.Fatalf("spawn children = %d, want 2", len(kids))
	}
	for _, e := range kids {
		if e.Evidence != model.EvidenceTrace || e.Confidence != 1 {
			t.Errorf("edge %+v: want trace evidence with confidence 1", e)
		}
	}
	if root.Turns != 1 || root.Status != model.RunDone {
		t.Errorf("root turns=%d status=%s", root.Turns, root.Status)
	}

	checkUsageMatchesMetrics(t, b, res)
}

// checkUsageMatchesMetrics asserts run usage adds up to Claude Code's own
// token.usage / cost.usage metrics within 1%.
func checkUsageMatchesMetrics(t *testing.T, b model.Batch, res rungraph.Result) {
	t.Helper()
	var tokens int64
	var cost float64
	for _, r := range res.Runs {
		tokens += r.Usage.Total()
		cost += r.Usage.CostUSD
	}
	var wantTokens, wantCost float64
	for _, m := range b.Metrics {
		switch m.Name {
		case "claude_code.token.usage":
			wantTokens += m.Value // delta temporality
		case "claude_code.cost.usage":
			wantCost += m.Value
		}
	}
	if wantTokens == 0 || wantCost == 0 {
		t.Fatal("fixture lacks token/cost metrics")
	}
	if d := math.Abs(float64(tokens)-wantTokens) / wantTokens; d > 0.01 {
		t.Errorf("tokens %d vs metric %.0f (%.2f%% off)", tokens, wantTokens, d*100)
	}
	if d := math.Abs(cost-wantCost) / wantCost; d > 0.01 {
		t.Errorf("cost %.6f vs metric %.6f (%.2f%% off)", cost, wantCost, d*100)
	}
}

// A background (run_in_background) subagent: the Agent tool returns at once,
// the subagent's spans still nest under it, and its completion arrives as a
// second interaction of the main agent.
func TestClaudeCodeAsyncSubagent(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeAsyncSubagent)
	res := rungraph.Assemble(b.Spans, b.Events)
	root := rootRun(t, res)
	kids := children(res, root.ID)
	if len(kids) != 1 || kids[0].Evidence != model.EvidenceTrace {
		t.Fatalf("spawn children = %+v, want 1 trace edge", kids)
	}
	if root.Turns != 2 {
		t.Errorf("root turns = %d, want 2 (prompt + completion notification)", root.Turns)
	}
	checkUsageMatchesMetrics(t, b, res)
}

// Without beta traces Claude Code still emits events with agent_id; the tree
// must still be recoverable, with weaker evidence.
func TestClaudeCodeEventsOnly(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	res := rungraph.Assemble(nil, b.Events)
	root := rootRun(t, res)
	kids := children(res, root.ID)
	if len(kids) != 2 {
		t.Fatalf("spawn children = %d, want 2", len(kids))
	}
	for _, e := range kids {
		if e.Evidence != model.EvidenceInferred || e.Confidence >= 1 {
			t.Errorf("events-only edge %+v should be inferred with confidence < 1", e)
		}
	}
}

func TestCopilotTaskSubagent(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CopilotTaskSubagent)
	res := rungraph.Assemble(b.Spans, b.Events)
	root := rootRun(t, res)
	kids := children(res, root.ID)
	if len(kids) != 1 {
		t.Fatalf("spawn children = %d, want 1", len(kids))
	}
	var child model.Run
	for _, r := range res.Runs {
		if r.ID == kids[0].To {
			child = r
		}
	}
	if child.AgentName != "explore" || kids[0].Evidence != model.EvidenceTrace {
		t.Errorf("child %+v edge %+v", child, kids[0])
	}
	if root.Turns != 2 {
		t.Errorf("root turns = %d, want 2 (user turn + agent_idle follow-up)", root.Turns)
	}
	if child.Usage.Total() == 0 || root.Usage.Total() == 0 {
		t.Error("usage missing")
	}
}

// Assembly must not depend on arrival order (late / out-of-order data).
func TestAssembleOrderIndependent(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	want := rungraph.Assemble(b.Spans, b.Events)
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20; i++ {
		r.Shuffle(len(b.Spans), func(i, j int) { b.Spans[i], b.Spans[j] = b.Spans[j], b.Spans[i] })
		r.Shuffle(len(b.Events), func(i, j int) { b.Events[i], b.Events[j] = b.Events[j], b.Events[i] })
		got := rungraph.Assemble(b.Spans, b.Events)
		if len(got.Runs) != len(want.Runs) || len(got.Edges) != len(want.Edges) {
			t.Fatalf("shuffle %d: shape changed", i)
		}
		for k := range want.Runs {
			w, g := want.Runs[k], got.Runs[k]
			if w.ID != g.ID || w.ParentID != g.ParentID || w.Usage != g.Usage || w.Turns != g.Turns || w.ToolCalls != g.ToolCalls {
				t.Fatalf("shuffle %d: run %d differs:\n got %+v\nwant %+v", i, k, g, w)
			}
		}
		for k := range want.Edges {
			if want.Edges[k] != got.Edges[k] {
				t.Fatalf("shuffle %d: edge %d differs", i, k)
			}
		}
	}
}
