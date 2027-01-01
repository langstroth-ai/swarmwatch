package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// triage: 8 live decisions, incumbent claude (preferred in all). claude ran
// 6 (4 of 6 succeeded: 0.667); llama explored 2 (2 of 2: beats); one local.
// Shadow: 4 decisions, 3 agree; the one disagreement succeeded where it ran.
func TestExplorationSummary(t *testing.T) {
	var ds []colony.RouteDecision
	for i := range 6 {
		ds = append(ds, colony.RouteDecision{Class: "triage", Chosen: "claude", Preferred: "claude", Mode: "live", Known: true,
			Success: map[bool]float64{true: 1, false: 0}[i < 4]})
	}
	ds = append(ds,
		colony.RouteDecision{Class: "triage", Chosen: "llama", Preferred: "claude", Mode: "live", Explore: true, Known: true, Success: 1, Local: true},
		colony.RouteDecision{Class: "triage", Chosen: "llama", Preferred: "claude", Mode: "live", Explore: true, Known: true, Success: 1},
		colony.RouteDecision{Class: "triage", Chosen: "claude", Shadow: "claude", Mode: "shadow"},
		colony.RouteDecision{Class: "triage", Chosen: "claude", Shadow: "claude", Mode: "shadow"},
		colony.RouteDecision{Class: "triage", Chosen: "llama", Shadow: "llama", Mode: "shadow"},
		colony.RouteDecision{Class: "triage", Chosen: "claude", Shadow: "llama", Mode: "shadow", Known: true, Success: 1},
	)
	cls, sh, local := colony.ExplorationSummary(ds)
	if len(cls) != 1 {
		t.Fatalf("classes %+v", cls)
	}
	c := cls[0]
	if c.Decisions != 8 || c.Explored != 2 || c.ExploreShare != 0.25 || c.Incumbent != "claude" || !near(c.IncumbentRate, 4.0/6) ||
		len(c.Challengers) != 1 || c.Challengers[0].SuccessRate != 1 || !c.Challengers[0].BeatsIncumbent || c.ChallengersBeat != 1 {
		t.Errorf("class %+v", c)
	}
	if sh.Decisions != 4 || sh.Agreement != 0.75 || sh.RerouteKnown != 1 || sh.RerouteSuccess != 1 {
		t.Errorf("shadow %+v", sh)
	}
	if local != 1.0/8 {
		t.Errorf("local share %v", local)
	}
}

func TestExplorationFromStore(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	g := &graph{session: "chat-1"}
	g.run("r", "llama", at(0), at(time.Hour))
	g.turn("t1", "r", model.OutcomeSuccess, at(time.Minute), at(2*time.Minute))
	g.turns[0].Endpoint = "gpu-a"
	g.save(t, st)
	if _, err := st.WriteBatch(ctx, model.Batch{Events: []model.Event{ev(colony.EventRouteDecision, at(time.Minute), map[string]string{
		"swarmwatch.turn.id": "t1", colony.AttrRouteClass: "triage", colony.AttrRoutePreferred: "claude", colony.AttrRouteExplore: "true"})}}); err != nil {
		t.Fatal(err)
	}
	now := at(time.Hour)
	rep, err := newService(t, st, now).Exploration(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Decisions != 1 || rep.LocalShare != 1 || len(rep.Classes) != 1 || rep.Classes[0].Challengers[0].Agent != "llama" ||
		rep.Classes[0].Challengers[0].SuccessRate != 1 || rep.Shadow.Agreement != -1 {
		t.Fatalf("report %+v", rep)
	}
}
