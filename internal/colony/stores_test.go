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

// 5h window: 0.4 → 0.6 over the last hour (0.2/h); 0.4 left runs out in
// 2 h, at 12:00, before the 13:00 reset. 7d window: 0.50 → 0.51 (0.01/h),
// 0.49 left = 49 h, after its reset in 24 h.
func TestStores(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	h := time.Hour
	if err := st.AppendPlanSamples(ctx, []store.PlanSample{
		{Time: at(9 * h), AccountID: "ba_1", Window: "5h", UsedRatio: 0.4, ResetsAt: at(13 * h)},
		{Time: at(10 * h), AccountID: "ba_1", Window: "5h", UsedRatio: 0.6, ResetsAt: at(13 * h)},
		{Time: at(9 * h), AccountID: "ba_1", Window: "7d", UsedRatio: 0.50, ResetsAt: at(34 * h)},
		{Time: at(10 * h), AccountID: "ba_1", Window: "7d", UsedRatio: 0.51, ResetsAt: at(34 * h)},
	}); err != nil {
		t.Fatal(err)
	}
	// Budget $100; month to date (from June 1) $70; the last 7 days spent
	// $70 → $0.4167/h; $30 left = 72 h, before July 1.
	if _, err := st.AppendLedger(ctx, []model.CostRecord{{ID: "c", LedgerKey: "k", SubjectKind: "turn", SubjectID: "t",
		BillingModel: model.BillingMetered, AmountUSD: 70, Start: at(5 * h), End: at(5 * h)}}); err != nil {
		t.Fatal(err)
	}
	now := at(10 * h)
	svc := newService(t, st, now)
	svc.Config.Timezone = "UTC"
	svc.Config.Stores.MonthlyBudgetUSD = 100
	rep, err := svc.Stores(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Stores) != 3 {
		t.Fatalf("stores %+v", rep.Stores)
	}
	w5, w7, b := rep.Stores[0], rep.Stores[1], rep.Stores[2]
	if w5.Name != "ba_1/5h" || !near(w5.BurnPerH, 0.2) || !near(w5.HoursLeft, 2) || !w5.RunsOutAt.Equal(at(12*h)) || !w5.BeforeReset {
		t.Errorf("5h %+v", w5)
	}
	if !near(w7.BurnPerH, 0.01) || !near(w7.HoursLeft, 49) || w7.BeforeReset {
		t.Errorf("7d %+v", w7)
	}
	if b.Kind != "monthly_budget" || b.Used != 70 || !near(b.BurnPerH, 70.0/168) || !near(b.HoursLeft, 30/(70.0/168)) || !b.BeforeReset ||
		!b.ResetsAt.Equal(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("budget %+v", b)
	}
	obs, _ := svc.Observe(ctx, alert.Rule{Name: "s", Kind: alert.KindStores}, now)
	if len(obs) != 1 || !obs[0].Active {
		t.Errorf("budget alert %+v", obs)
	}
	// Nothing left: runs out now.
	if s := (colony.Stock{Used: 1, Limit: 1}).Forecast(now); s.HoursLeft != 0 || !s.BeforeReset {
		t.Errorf("empty %+v", s)
	}
	// No burn: never.
	if s := (colony.Stock{Used: 0.2, Limit: 1}).Forecast(now); s.HoursLeft != -1 || s.BeforeReset {
		t.Errorf("idle %+v", s)
	}
}
