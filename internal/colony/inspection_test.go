package colony_test

import (
	"context"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func turnsOf(agent string, ok, fail int) []model.Turn {
	var out []model.Turn
	for range ok {
		out = append(out, model.Turn{AgentName: agent, Outcome: model.OutcomeSuccess})
	}
	for range fail {
		out = append(out, model.Turn{AgentName: agent, Outcome: model.OutcomeError})
	}
	return out
}

func TestBroodPattern(t *testing.T) {
	// A solid column: alice fails 4 of 6.
	st, why, cells := colony.BroodPattern(append(turnsOf("alice", 2, 4), turnsOf("bob", 5, 0)...), 5)
	if st != colony.Red || !strings.Contains(why, "solid column of failures: alice") || len(cells) != 2 || cells[0].Failed != 4 {
		t.Errorf("solid: %s %q %+v", st, why, cells)
	}
	// Spotty: 1 of 5 and 1 of 4 → 2 of 9 (22%) across two agents.
	st, why, _ = colony.BroodPattern(append(turnsOf("alice", 4, 1), turnsOf("bob", 3, 1)...), 5)
	if st != colony.Red || !strings.Contains(why, "spotty brood: 2 of 9") {
		t.Errorf("spotty: %s %q", st, why)
	}
	// Scattered and rare: 1 of 10.
	if st, _, _ = colony.BroodPattern(append(turnsOf("alice", 5, 1), turnsOf("bob", 4, 0)...), 5); st != colony.Green {
		t.Errorf("healthy: %s", st)
	}
}

func TestInspectionTilesAndLog(t *testing.T) {
	ctx := context.Background()
	svc, now := slowGate(t)
	rep, err := svc.Inspection(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	by := map[string]colony.Tile{}
	for _, tl := range rep.Tiles {
		names = append(names, tl.Name)
		by[tl.Name] = tl
	}
	if strings.Join(names, ",") != "queenright,brood,stores,space,swarm_cells,pests,temperament,entrance" {
		t.Fatalf("tile order %v", names)
	}
	if sp := by["space"]; sp.Status != colony.Red || !strings.Contains(sp.Reason, "gate review is the bottleneck") {
		t.Errorf("space %+v", sp)
	}
	if rep.Last != nil {
		t.Error("no inspection logged yet")
	}
	in, err := svc.RecordInspection(ctx, "  slow review week  ", now)
	if err != nil || in.Note != "slow review week" || len(in.Tiles) != 8 {
		t.Fatalf("record %+v %v", in, err)
	}
	prev := []store.TileRecord{{Name: "space", Status: colony.Green}, {Name: "brood", Status: by["brood"].Status}}
	ch := colony.CompareTiles(prev, rep.Tiles)
	if len(ch) != 1 || ch[0] != (colony.TileChange{Name: "space", From: colony.Green, To: colony.Red}) {
		t.Errorf("changes %+v", ch)
	}
	rep, _ = svc.Inspection(ctx, now, 0)
	if rep.Last == nil || rep.Last.ID != in.ID || len(rep.Changes) != 0 {
		t.Errorf("after logging: last %+v changes %+v", rep.Last, rep.Changes)
	}
}
