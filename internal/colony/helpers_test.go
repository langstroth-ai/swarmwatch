package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// t0 anchors every synthetic fixture in this package.
var t0 = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

func newStore(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newService(t *testing.T, st *sqlite.Store, now time.Time) *colony.Service {
	t.Helper()
	cfg, err := colony.LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	return &colony.Service{Store: st, Config: cfg, Now: func() time.Time { return now }}
}

// graph is a synthetic session: runs with their stage state, and
// cross-run edges with hand-off times.
type graph struct {
	session string
	runs    []model.Run
	states  []model.RunState
	edges   []model.Edge
	turns   []model.Turn
}

// turn adds a completed turn to run (agent from the run).
func (g *graph) turn(id, run string, outcome model.Outcome, start, end time.Time) *graph {
	agent := ""
	for _, r := range g.runs {
		if r.ID == run {
			agent = r.AgentName
		}
	}
	g.turns = append(g.turns, model.Turn{ID: id, RunID: run, Runtime: "ligus", SessionID: g.session, AgentName: agent,
		Seq: len(g.turns) + 1, Outcome: outcome, Start: start, End: end, LastProgress: end})
	return g
}

func (g *graph) run(id, agent string, start, end time.Time) *graph {
	g.runs = append(g.runs, model.Run{ID: id, RootID: id, Runtime: "ligus", SessionID: g.session, AgentName: agent,
		Status: model.RunDone, Start: start, End: end})
	return g
}

func (g *graph) stage(id, wf, stage, kind, status string, start, end time.Time) *graph {
	g.run(id, "", start, end)
	g.states = append(g.states, model.RunState{RunID: id, WorkflowRunID: wf, StageID: stage, StageKind: kind, StageStatus: status})
	return g
}

func (g *graph) edge(from, to string, kind model.EdgeKind, ready, claimed time.Time) *graph {
	g.edges = append(g.edges, model.Edge{From: from, To: to, Kind: kind, Evidence: model.EvidenceExplicit, Confidence: 1,
		ReadyAt: ready, ClaimedAt: claimed})
	return g
}

func (g *graph) save(t *testing.T, st *sqlite.Store) {
	t.Helper()
	ctx := context.Background()
	if err := st.ReplaceGraph(ctx, store.SessionRef{Runtime: "ligus", SessionID: g.session},
		store.Graph{Runs: g.runs, States: g.states, Turns: g.turns}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range g.runs {
		ids = append(ids, r.ID)
	}
	if err := st.ApplyCrossLinks(ctx, ids, g.edges, nil); err != nil {
		t.Fatal(err)
	}
}
