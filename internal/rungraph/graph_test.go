package rungraph_test

import (
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
)

func TestResolveRules(t *testing.T) {
	links := []model.RunLink{
		// wrap: B was launched from inside A.
		{RunID: "A", Role: model.LinkProvides, Key: "run:w1", Time: at(0)},
		{RunID: "B", Role: model.LinkNeeds, Key: "run:w1", Time: at(5)},
		// B also answers C's message (hand-off), lower tree priority.
		{RunID: "C", TurnID: "c1", Role: model.LinkProvides, Key: "msg:m1", Time: at(10)},
		{RunID: "B", TurnID: "b2", Role: model.LinkNeeds, Key: "msg:m1", Time: at(13)},
		// D answers C too and has no better parent.
		{RunID: "D", TurnID: "d1", Role: model.LinkNeeds, Key: "msg:m1", Time: at(11)},
		// Needs nobody provides.
		{RunID: "E", Role: model.LinkNeeds, Key: "msg:from-user"},
	}
	res := rungraph.Resolve(links)
	if res.Parents["B"] != "A" || res.Parents["D"] != "C" || res.Parents["E"] != "" {
		t.Errorf("parents %+v", res.Parents)
	}
	if len(res.Edges) != 3 {
		t.Fatalf("edges %+v", res.Edges)
	}
	for _, e := range res.Edges {
		switch {
		case e.From == "A":
			if e.Kind != model.EdgeSpawn || e.Evidence != model.EvidenceExplicit {
				t.Errorf("wrap edge %+v", e)
			}
		case e.To == "B":
			if e.Kind != model.EdgeHandoff || e.WaitMS != 3000 {
				t.Errorf("handoff C→B %+v", e)
			}
		case e.To == "D":
			if e.WaitMS != 1000 {
				t.Errorf("handoff C→D %+v", e)
			}
		}
	}
	if len(res.Needers) != 3 {
		t.Errorf("needers %v", res.Needers)
	}
	// Cycles never survive into the tree.
	cyc := rungraph.Resolve([]model.RunLink{
		{RunID: "X", Role: model.LinkProvides, Key: "run:x"}, {RunID: "Y", Role: model.LinkNeeds, Key: "run:x"},
		{RunID: "Y", Role: model.LinkProvides, Key: "run:y"}, {RunID: "X", Role: model.LinkNeeds, Key: "run:y"},
	})
	if len(cyc.Parents) != 1 {
		t.Errorf("cycle parents %+v", cyc.Parents)
	}
}

func TestAnalyzeCriticalPath(t *testing.T) {
	cost := func(c float64) model.Usage { return model.Usage{CostUSD: c, OutputTokens: 1, Reported: true} }
	runs := []model.Run{
		{ID: "root", Start: at(0), End: at(100), Usage: cost(1)},
		{ID: "a", ParentID: "root", Start: at(10), End: at(40), Usage: cost(2)},
		{ID: "b", ParentID: "root", Start: at(20), End: at(80), Usage: cost(3)},
		{ID: "b1", ParentID: "b", Start: at(30), End: at(120), Usage: cost(4)}, // outlives everyone
		{ID: "c", ParentID: "root", Start: at(85), End: at(90), Usage: cost(5)},
	}
	m := rungraph.Analyze(runs)
	if m.RootID != "root" || m.Depth != 2 || m.MaxFanOut != 3 || m.Wall != 120_000 {
		t.Fatalf("metrics %+v", m)
	}
	var path []string
	for _, s := range m.CriticalPath {
		path = append(path, s.RunID+"@"+s.Start.Sub(t0).String()+"-"+s.End.Sub(t0).String())
	}
	// Walking back from the end: b1 (via b) is last; before b started, a
	// was the child still running; before that, root itself.
	want := []string{"root@0s-10s", "a@10s-20s", "b@20s-30s", "b1@30s-2m0s"}
	if len(path) != len(want) {
		t.Fatalf("path %v, want %v", path, want)
	}
	for i := range want {
		if path[i] != want[i] {
			t.Errorf("path %v, want %v", path, want)
		}
	}
	per := map[string]rungraph.RunMetrics{}
	for _, r := range m.PerRun {
		per[r.RunID] = r
	}
	if per["root"].TotalUsage.CostUSD != 15 || per["root"].SelfUsage.CostUSD != 1 || per["b"].TotalUsage.CostUSD != 7 {
		t.Errorf("costs root=%+v b=%+v", per["root"], per["b"])
	}
	if !per["b1"].Critical || per["c"].Critical || !per["a"].Critical || per["b"].Subtree != 1 {
		t.Errorf("per-run %+v", per)
	}
}

// Sequential workflow stages under a workflow run chain on the critical
// path, gate wait included.
func TestAnalyzeStages(t *testing.T) {
	runs := []model.Run{
		{ID: "wf", Start: at(0), End: at(400)},
		{ID: "draft", ParentID: "wf", Start: at(1), End: at(9)},
		{ID: "review", ParentID: "wf", Start: at(10), End: at(365)},
		{ID: "ship", ParentID: "wf", Start: at(366), End: at(380)},
	}
	m := rungraph.Analyze(runs)
	var ids []string
	for _, s := range m.CriticalPath {
		ids = append(ids, s.RunID)
	}
	want := "wf draft wf review wf ship wf"
	if got := join(ids); got != want {
		t.Errorf("path %q, want %q", got, want)
	}
}

func join(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

func TestJoinEndpointQueue(t *testing.T) {
	ttft, start := int64(4000), int64(0)
	turns := []model.Turn{
		{ID: "busy", Endpoint: "gpu", Start: at(100), End: at(110), StartMS: &start, TTFTMS: &ttft},
		{ID: "idle", Endpoint: "gpu", Start: at(200), End: at(210), StartMS: &start, TTFTMS: &ttft},
		{ID: "explicit", Endpoint: "gpu", Start: at(100), End: at(110), QueueMS: &start, QueueEvidence: model.EvidenceExplicit},
		{ID: "elsewhere", Endpoint: "other", Start: at(100), End: at(110)},
	}
	samples := map[string][]rungraph.LoadSample{"gpu": {
		{At: at(85), Deferred: 0}, {At: at(97), Deferred: 2}, {At: at(102), Deferred: 1}, {At: at(103), Deferred: 0},
		{At: at(195), Deferred: 0}, {At: at(210), Deferred: 0},
	}}
	if n := rungraph.JoinEndpointQueue(turns, samples, 15*time.Second); n != 1 {
		t.Fatalf("joined %d turns, want 1", n)
	}
	if ms(turns[0].QueueMS) != 3000 || turns[0].QueueEvidence != model.EvidenceInferred {
		t.Errorf("busy turn queue %d (%s)", ms(turns[0].QueueMS), turns[0].QueueEvidence)
	}
	if turns[1].QueueMS != nil || ms(turns[2].QueueMS) != 0 || turns[3].QueueMS != nil {
		t.Errorf("others: %+v", turns[1:])
	}
}
