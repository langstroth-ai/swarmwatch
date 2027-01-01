package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func TestPerilHoldsDanceScoreAtFloor(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	h := time.Hour
	g := &graph{session: "chat-1"}
	g.run("ra", "alice", at(0), at(h)).run("rb", "bob", at(0), at(h)).run("rc", "carol", at(0), at(h))
	g.turn("ta", "ra", model.OutcomeSuccess, at(h), at(h))
	g.turn("tb", "rb", model.OutcomeSuccess, at(h), at(h))
	g.turn("tc", "rc", model.OutcomeSuccess, at(h), at(h))
	g.turns[0].Endpoint, g.turns[1].Endpoint = "gpu-a", "gpu-b"
	g.save(t, st)
	if err := st.DeclareBillingAccount(ctx, model.BillingAccount{ID: "ba_x", Provider: "anthropic", Kind: model.BillingKindSubscriptionPlan,
		Plan: "claude-max"}, at(0)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendLedger(ctx, []model.CostRecord{{ID: "c", LedgerKey: "k", SubjectKind: "turn", SubjectID: "tc", TurnID: "tc",
		BillingModel: model.BillingSubscription, BillingAccountID: "ba_x", Start: at(h), End: at(h)}}); err != nil {
		t.Fatal(err)
	}
	fired := at(90 * time.Minute)
	if err := st.SaveAlerts(ctx, []store.Alert{
		{ID: "al1", Rule: "kv-cache-full", Severity: "warning", State: store.AlertFiring, Labels: map[string]string{"endpoint": "gpu-a"},
			Since: fired, FiredAt: fired},
		{ID: "al2", Rule: "plan-window-95", Severity: "critical", State: store.AlertFiring,
			Labels: map[string]string{"plan": "claude-max", "window": "5h"}, Since: fired, FiredAt: fired},
	}, nil, []store.AlertTransition{
		{AlertID: "al1", Rule: "kv-cache-full", State: store.AlertFiring, Labels: map[string]string{"endpoint": "gpu-a"}, At: fired},
		{AlertID: "al2", Rule: "plan-window-95", State: store.AlertFiring, Labels: map[string]string{"plan": "claude-max"}, At: fired},
	}); err != nil {
		t.Fatal(err)
	}
	now := at(2 * h)
	svc := newService(t, st, now)
	rep, err := svc.DanceFloor(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep.Cells {
		switch c.Agent {
		case "alice", "carol":
			if c.Score != 0 || c.RawScore == nil || *c.RawScore <= 0.5 || len(c.Peril) != 1 {
				t.Errorf("%s in peril: %+v", c.Agent, c)
			}
		case "bob":
			if c.Score <= 0.5 || c.Peril != nil {
				t.Errorf("bob untouched: %+v", c)
			}
		}
	}
	pr, err := svc.Perils(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Active) != 2 || pr.Active[0].RouteKind != "endpoint" || pr.Active[1].Route != "claude-max" || len(pr.History) != 2 {
		t.Errorf("perils %+v", pr)
	}
}
