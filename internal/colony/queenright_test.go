package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func beat(scope, id, seq, holder, epoch string, tm time.Time) model.Event {
	return ev(colony.EventCoordHeartbeat, tm, map[string]string{colony.AttrCoordScope: scope, colony.AttrCoordScopeID: id,
		colony.AttrCoordBeat: seq, colony.AttrCoordHolder: holder, colony.AttrCoordEpoch: epoch, colony.AttrCoordLeaseMS: "60000"})
}

func got(scope, id, seq, member string, tm time.Time) model.Event {
	return ev(colony.EventCoordReceived, tm, map[string]string{colony.AttrCoordScope: scope, colony.AttrCoordScopeID: id,
		colony.AttrCoordBeat: seq, colony.AttrCoordMember: member})
}

// ws1: three beats, lease 60 s, four members; reach falls 1 → 0.75 → 0.5.
// ws2: two holders on one epoch, then silence: lapsed and split brain.
// ws3: no heartbeats, a Ligus turn completed 1 m ago: active by fallback.
func TestQueenright(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	m, s := time.Minute, time.Second
	evs := []model.Event{
		beat("workspace", "ws1", "1", "h1", "1", at(8*m)), beat("workspace", "ws1", "2", "h1", "1", at(9*m)),
		beat("workspace", "ws1", "3", "h1", "1", at(9*m+40*s)),
		beat("workspace", "ws2", "1", "h2", "3", at(5*m)), beat("workspace", "ws2", "2", "h3", "3", at(5*m+10*s)),
	}
	for _, mem := range []string{"a", "b", "c", "d"} {
		evs = append(evs, got("workspace", "ws1", "1", mem, at(8*m+10*s)))
	}
	for _, mem := range []string{"a", "b", "c"} {
		evs = append(evs, got("workspace", "ws1", "2", mem, at(9*m+5*s)))
	}
	evs = append(evs, got("workspace", "ws1", "2", "d", at(9*m+90*s)), // after the lease: not reached
		got("workspace", "ws1", "3", "a", at(9*m+45*s)), got("workspace", "ws1", "3", "b", at(9*m+45*s)))
	if _, err := st.WriteBatch(ctx, model.Batch{Events: evs}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{Turns: []store.LigusTurn{{MessageID: "m1", SpanID: "s1",
		WorkspaceID: "ws3", ChatID: "c", Role: "agent", MsgKind: "message", RunID: "r", CreatedAt: at(8 * m), CompletedAt: at(9 * m),
		Outcome: model.OutcomeSuccess}}}); err != nil {
		t.Fatal(err)
	}
	now := at(10 * m)
	svc := newService(t, st, now)
	rep, err := svc.Queenright(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]colony.Coordinator{}
	for _, c := range rep.Coordinators {
		by[c.ScopeID] = c
	}
	w1 := by["ws1"]
	if w1.Status != colony.QueenRight || w1.AgeMS != 20_000 || w1.LeaseMS != 60_000 || w1.Members != 4 || w1.Reach != 0.5 ||
		len(w1.ReachTrend) != 2 || w1.ReachTrend[0] != 1 || w1.ReachTrend[1] != 0.75 || len(w1.Holders) != 1 || w1.SplitBrain {
		t.Errorf("ws1 %+v", w1)
	}
	w2 := by["ws2"]
	if w2.Status != colony.QueenLapsed || !w2.SplitBrain || len(w2.Holders) != 2 || w2.Reach != -1 || w2.AgeMS != 290_000 {
		t.Errorf("ws2 %+v", w2)
	}
	if w3 := by["ws3"]; w3.Status != colony.QueenActive || w3.Evidence != colony.EvidenceAct || w3.AgeMS != 60_000 {
		t.Errorf("ws3 %+v", w3)
	}
	win := alert.Duration{Duration: time.Hour}
	for _, tc := range []struct {
		check  string
		thr    float64
		active []string
	}{
		{colony.CheckLease, 0, []string{"ws2"}},
		{colony.CheckSplitBrain, 0, []string{"ws2"}},
		{colony.CheckReach, 0.6, []string{"ws1"}},
	} {
		r := alert.Rule{Name: "q", Kind: alert.KindQueenright, Window: win, Threshold: tc.thr, ColonyParams: alert.ColonyParams{Check: tc.check}}
		if err := r.Validate(); err != nil {
			t.Fatal(err)
		}
		obs, err := svc.Observe(ctx, r, now)
		if err != nil {
			t.Fatal(err)
		}
		var act []string
		for _, o := range obs {
			if o.Labels["scope_id"] == "ws3" {
				t.Errorf("%s: fallback scope observed %+v", tc.check, o)
			}
			if o.Active {
				act = append(act, o.Labels["scope_id"])
			}
		}
		if len(act) != len(tc.active) || (len(act) > 0 && act[0] != tc.active[0]) {
			t.Errorf("%s active %v, want %v", tc.check, act, tc.active)
		}
	}
}
