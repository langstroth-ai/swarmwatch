package normalize_test

import (
	"context"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// A real Codex 0.145.0 capture with traces on: the main conversation runs
// one shell command and spawns a sub-agent (multi_agent_v1spawn_agent) that
// runs another. It assembles into one tree of two runs, one turn each, with
// the tool calls counted and the sub-agent joined by its spawn call id.
func TestCodexSubagentCapture(t *testing.T) {
	ctx := context.Background()
	st := replayInto(t, testfixtures.CodexSubagent, testfixtures.CodexSubagent)
	roots, err := st.ListRuns(ctx, store.RunFilter{RootsOnly: true})
	if err != nil || len(roots) != 1 {
		t.Fatalf("roots = %d, %v; want 1 (the sub-agent is a child, not a root)", len(roots), err)
	}
	root := roots[0]
	if root.Descendants != 1 {
		t.Errorf("descendants = %d, want 1", root.Descendants)
	}
	if root.TreeUsage.ReasoningTokens <= root.Usage.ReasoningTokens || root.Usage.ReasoningTokens == 0 {
		t.Errorf("tree reasoning tokens %d, run %d: the tree must add the sub-agent's", root.TreeUsage.ReasoningTokens, root.Usage.ReasoningTokens)
	}
	tree, err := st.Tree(ctx, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Runs) != 2 || len(tree.Edges) != 1 {
		t.Fatalf("tree: %d runs, %d edges; want 2 and 1", len(tree.Runs), len(tree.Edges))
	}
	if e := tree.Edges[0]; e.From != root.ID || e.Kind != model.EdgeSpawn || e.Evidence != model.EvidenceExplicit {
		t.Errorf("edge %+v, want spawn from the root with explicit evidence", e)
	}
	for _, r := range tree.Runs {
		if r.Turns != 1 {
			t.Errorf("run %s turns = %d, want 1 (no synthetic turn beside the turn span)", r.ID, r.Turns)
		}
		if r.ToolCalls == 0 {
			t.Errorf("run %s tool calls = 0, want the codex.tool_result calls", r.ID)
		}
	}
	turns, err := st.Turns(ctx, store.TurnFilter{RootID: root.ID})
	if err != nil || len(turns) != 2 {
		t.Fatalf("turns = %d, %v; want 2", len(turns), err)
	}
	for _, x := range turns {
		if x.ToolCalls == 0 || x.ModelCalls == 0 || x.Outcome != model.OutcomeSuccess {
			t.Errorf("turn %s: tools %d calls %d outcome %q", x.ID, x.ToolCalls, x.ModelCalls, x.Outcome)
		}
		if x.RunID == root.ID && x.TriggerKind != model.TriggerUser {
			t.Errorf("root turn trigger %q, want user", x.TriggerKind)
		}
	}
}
