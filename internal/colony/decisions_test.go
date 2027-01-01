package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Three synthetic proposal sets (E1):
//
//	s1: a, b, c proposed at 0, 1, 2 m; c reaches quorum at 10 m (front-runner); b is
//	    stopped by c at 11 m; the human picks c at 30 m. Not herding, agreement.
//	s2: d, e at 0, 1 m; d reaches quorum at 5 m; human picks d at 20 m; d is later
//	    reverted. Herding, agreement, reverted.
//	s3: f alone, decided f at 8 m with no quorum event: not contested, no agreement.
func TestDecisions(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	m := time.Minute
	set := func(name, set, p string, tm time.Time, extra map[string]string) model.Event {
		a := map[string]string{colony.AttrSetID: set}
		if p != "" {
			a["swarmwatch.proposal.id"] = p
		}
		for k, v := range extra {
			a[k] = v
		}
		return ev(name, tm, a)
	}
	h1, h2, h3 := at(0), at(time.Hour), at(2*time.Hour)
	evs := []model.Event{
		set(colony.EventSetOpened, "s1", "", h1, map[string]string{colony.AttrSetQuorumK: "2"}),
		set("swarmwatch.proposal.created", "s1", "a", h1, nil),
		set("swarmwatch.proposal.created", "s1", "b", h1.Add(m), nil),
		set("swarmwatch.proposal.created", "s1", "c", h1.Add(2*m), nil),
		set(colony.EventSetQuorum, "s1", "c", h1.Add(10*m), nil),
		set(colony.EventSetStopped, "s1", "b", h1.Add(11*m), map[string]string{colony.AttrStoppedBy: "c"}),
		set(colony.EventSetDecided, "s1", "", h1.Add(30*m), map[string]string{colony.AttrSetWinner: "c"}),
		set(colony.EventSetOpened, "s2", "", h2, nil),
		set("swarmwatch.proposal.created", "s2", "d", h2, nil),
		set("swarmwatch.proposal.created", "s2", "e", h2.Add(m), nil),
		set(colony.EventSetQuorum, "s2", "d", h2.Add(5*m), nil),
		set(colony.EventSetDecided, "s2", "", h2.Add(20*m), map[string]string{colony.AttrSetWinner: "d"}),
		set(colony.EventSetOpened, "s3", "", h3, nil),
		set("swarmwatch.proposal.created", "s3", "f", h3, nil),
		set(colony.EventSetDecided, "s3", "", h3.Add(8*m), map[string]string{colony.AttrSetWinner: "f"}),
	}
	if _, err := st.WriteBatch(ctx, model.Batch{Events: evs}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendOutcomes(ctx, []store.Outcome{{ID: "o", SubjectKind: "proposal", SubjectID: "d", Kind: "revert", Source: "live",
		Time: at(3 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{Proposals: []store.LigusProposal{
		{ID: "c", WorkspaceID: "ws", ChatID: "c", Kind: "decision", Status: "approved", RunID: "run-c", CreatedAt: h1.Add(2 * m)},
		{ID: "b", WorkspaceID: "ws", ChatID: "c", Kind: "decision", Status: "open", RunID: "run-b", CreatedAt: h1.Add(m)},
	}}); err != nil {
		t.Fatal(err)
	}
	now := at(4 * time.Hour)
	rep, err := newService(t, st, now).Decisions(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Decisions) != 3 {
		t.Fatalf("decisions %+v", rep.Decisions)
	}
	s1, s2, s3 := rep.Decisions[0], rep.Decisions[1], rep.Decisions[2]
	if len(s1.Alternatives) != 3 || s1.FrontRunner != "c" || s1.Winner != "c" || s1.FirstWon || s1.Agreement == nil || !*s1.Agreement ||
		s1.TimeToQuorumMS != (10*m).Milliseconds() || s1.TimeToDecisionMS != (30*m).Milliseconds() || s1.QuorumK != "2" {
		t.Errorf("s1 %+v", s1)
	}
	kinds := map[model.EdgeKind]int{}
	var stop model.Edge
	for _, e := range s1.Edges {
		kinds[e.Kind]++
		if e.Kind == model.EdgeStop {
			stop = e
		}
	}
	if kinds[model.EdgeAlternative] != 3 || kinds[model.EdgeStop] != 1 || stop.From != "run-c" || stop.To != "run-b" {
		t.Errorf("s1 edges %+v", s1.Edges)
	}
	if !s2.FirstWon || !s2.Reverted || s2.Agreement == nil || !*s2.Agreement {
		t.Errorf("s2 %+v", s2)
	}
	if s3.Agreement != nil || s3.TimeToQuorumMS != -1 || !s3.FirstWon {
		t.Errorf("s3 %+v", s3)
	}
	sm := rep.Summary
	// Contested: s1, s2. Herding 1/2; agreement 2/2; reverts 1 of 3 winners;
	// median quorum of [10m, 5m] = 5m; median decision of [30m, 20m, 8m] = 20m.
	if sm.Sets != 3 || sm.Decided != 3 || sm.Contested != 2 || sm.MeanAlternatives != 2.5 || sm.HerdingRate != 0.5 ||
		sm.AgreementRate != 1 || !near(sm.RevertRate, 1.0/3) || sm.MedianQuorumMS != (5*m).Milliseconds() ||
		sm.MedianDecisionMS != (20*m).Milliseconds() {
		t.Errorf("summary %+v", sm)
	}
}
