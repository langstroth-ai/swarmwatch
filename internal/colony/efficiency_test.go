package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func TestEfficiencyPure(t *testing.T) {
	rows := []model.CostRecord{
		{RunID: "m1", TurnID: "t1", BillingModel: model.BillingMetered, AmountUSD: 2, APIEquivUSD: 2},
		{RunID: "m2", TurnID: "t2", BillingModel: model.BillingMetered, AmountUSD: 1, APIEquivUSD: 1},
		{RunID: "s1", TurnID: "t3", BillingModel: model.BillingSubscription, APIEquivUSD: 5},
		{RunID: "c1", TurnID: "t4", BillingModel: model.BillingCompute, AmountUSD: 0.1, KWh: 0.5},
		{BillingModel: model.BillingCompute, Bucket: model.BucketIdle, AmountUSD: 0.3, KWh: 1.5, Host: "gpu"},
	}
	got, idle := colony.Efficiency(colony.EfficiencyInput{
		Rows:      rows,
		RootOf:    map[string]string{"m1": "T1", "m2": "T1", "s1": "T2", "c1": "T3"},
		ArmOf:     map[string]string{"T1": "batched"},
		Work:      map[string]colony.Work{"T1": {Accepted: 2, Lines: 10}, "T2": {Accepted: 1}, "T3": {Stages: 1}},
		WindowPct: map[string]float64{"5h": 30},
	})
	if len(got) != 3 {
		t.Fatalf("rows %+v", got)
	}
	c, m, s := got[0], got[1], got[2]
	if m.BillingModel != "metered" || m.Arm != "batched" || m.Binding != "usd" || m.CostUSD != 3 || m.Trees != 1 || m.Turns != 2 ||
		m.Accepted != 2 || m.Lines != 10 || m.USDPerAccepted != 1.5 || m.TurnsPerAccepted != 1 || m.APIEquivUSD != 0 {
		t.Errorf("metered %+v", m)
	}
	if s.BillingModel != "subscription" || s.Binding != "window_pct" || s.APIEquivUSD != 5 || s.Accepted != 1 ||
		s.WindowPctPerAccepted["5h"] != 30 || s.USDPerAccepted != 0 {
		t.Errorf("subscription %+v", s)
	}
	if c.BillingModel != "compute" || c.Binding != "kwh" || c.KWh != 0.5 || c.Stages != 1 || c.USDPerAccepted != -1 {
		t.Errorf("compute %+v", c)
	}
	if idle.KWh != 1.5 || idle.CostUSD != 0.3 || idle.Share != 0.75 {
		t.Errorf("idle %+v", idle)
	}
}

func TestWindowPctConsumed(t *testing.T) {
	ps := []store.PlanSample{
		{Time: at(0), AccountID: "a", Window: "5h", UsedRatio: 0.1},
		{Time: at(time.Hour), AccountID: "a", Window: "5h", UsedRatio: 0.3},
		{Time: at(2 * time.Hour), AccountID: "a", Window: "5h", UsedRatio: 0.05}, // reset
		{Time: at(3 * time.Hour), AccountID: "a", Window: "5h", UsedRatio: 0.15},
		{Time: at(0), AccountID: "a", Window: "7d", UsedRatio: 0.5},
		{Time: at(3 * time.Hour), AccountID: "a", Window: "7d", UsedRatio: 0.52},
	}
	got := colony.WindowPctConsumed(ps)
	if !near(got["5h"], 30) || !near(got["7d"], 2) {
		t.Errorf("%v", got)
	}
}

// Over the store: work reaches the billing model through the run tree.
func TestEfficiencyFromStore(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	h := time.Hour
	g := &graph{session: "chat-1"}
	g.run("lig", "alice", at(0), at(2*h)).run("cc", "claude", at(0), at(2*h))
	g.save(t, st)
	// The runtime session hangs under the Ligus run (as the cross-session
	// join would make it).
	if err := st.ApplyCrossLinks(ctx, []string{"cc"}, nil, map[string]string{"cc": "lig"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendLedger(ctx, []model.CostRecord{{ID: "c1", LedgerKey: "k1", RunID: "cc", TurnID: "t1", SubjectKind: "turn",
		SubjectID: "t1", BillingModel: model.BillingMetered, AmountUSD: 4, Start: at(h), End: at(h)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{Proposals: []store.LigusProposal{
		{ID: "p1", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "applied", RunID: "lig", CreatedAt: at(h),
			DecidedAt: at(h), AppliedAt: at(h), DiffAdded: 7, DiffRemoved: 3},
		{ID: "p2", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "approved", RunID: "lig", CreatedAt: at(h), DecidedAt: at(h)},
	}}); err != nil {
		t.Fatal(err)
	}
	now := at(2 * h)
	rep, err := newService(t, st, now).Efficiency(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 1 || rep.Rows[0].Accepted != 2 || rep.Rows[0].Lines != 10 || rep.Rows[0].USDPerAccepted != 2 ||
		rep.Work.Accepted != 2 {
		t.Fatalf("report %+v", rep)
	}
}
