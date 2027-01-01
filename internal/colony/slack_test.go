package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func TestSlack(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	m := time.Minute
	pt := func(name, ep string, tm time.Duration, v float64) model.MetricPoint {
		return model.MetricPoint{Name: name, Runtime: "llamacpp", Time: at(tm), Value: v, Labels: map[string]string{"endpoint": ep}}
	}
	// gpu-a: 4 slots, busy 4 then 3: free 0 and 0.25 → 0.125 (right).
	// gpu-b: 4 slots, busy 0 twice: free 1 (loose). vllm-c: KV 0.97 → 0.03 (tight).
	if _, err := st.WriteBatch(ctx, model.Batch{Metrics: []model.MetricPoint{
		pt(colony.LlamaSlotsTotal, "gpu-a", 10*m, 4), pt(colony.LlamaSlotsBusy, "gpu-a", 10*m, 4),
		pt(colony.LlamaSlotsTotal, "gpu-a", 20*m, 4), pt(colony.LlamaSlotsBusy, "gpu-a", 20*m, 3),
		pt(colony.LlamaSlotsTotal, "gpu-b", 10*m, 4), pt(colony.LlamaSlotsBusy, "gpu-b", 10*m, 0),
		pt(colony.LlamaSlotsTotal, "gpu-b", 20*m, 4), pt(colony.LlamaSlotsBusy, "gpu-b", 20*m, 0),
		pt("vllm:kv_cache_usage_perc", "vllm-c", 20*m, 0.97),
	}}); err != nil {
		t.Fatal(err)
	}
	// Host desk: 2 kWh, 1.5 idle ($0.45) → 0.75 loose.
	if _, err := st.AppendLedger(ctx, []model.CostRecord{
		{ID: "a", LedgerKey: "a", SubjectKind: "host", SubjectID: "desk", Host: "desk", BillingModel: model.BillingCompute, KWh: 0.5,
			AmountUSD: 0.15, Start: at(10 * m), End: at(20 * m)},
		{ID: "b", LedgerKey: "b", SubjectKind: "host", SubjectID: "desk", Host: "desk", Bucket: model.BucketIdle,
			BillingModel: model.BillingCompute, KWh: 1.5, AmountUSD: 0.45, Start: at(10 * m), End: at(20 * m)},
	}); err != nil {
		t.Fatal(err)
	}
	// Plan: 0.5 used, burning 0.1/h, resets in 2 h → 0.7 projected → 0.3 headroom (right).
	if err := st.AppendPlanSamples(ctx, []store.PlanSample{
		{Time: at(0), AccountID: "ba", Window: "5h", UsedRatio: 0.4, ResetsAt: at(3 * time.Hour)},
		{Time: at(time.Hour), AccountID: "ba", Window: "5h", UsedRatio: 0.5, ResetsAt: at(3 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	now := at(time.Hour)
	rep, err := newService(t, st, now).Slack(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]colony.Slack{}
	for _, g := range rep.Gauge {
		got[g.Kind+"/"+g.Name] = g
	}
	for k, want := range map[string]struct {
		h      float64
		status string
	}{
		"endpoint/gpu-a":  {0.125, colony.SlackRight},
		"endpoint/gpu-b":  {1, colony.SlackLoose},
		"endpoint/vllm-c": {0.03, colony.SlackTight},
		"host/desk":       {0.75, colony.SlackLoose},
		"plan/ba/5h":      {0.3, colony.SlackRight},
	} {
		g, ok := got[k]
		if !ok || !near(g.Headroom, want.h) || g.Status != want.status {
			t.Errorf("%s = %+v, want %v %s", k, g, want.h, want.status)
		}
	}
	if got["host/desk"].IdleCostUSD != 0.45 {
		t.Errorf("idle cost %+v", got["host/desk"])
	}
}
