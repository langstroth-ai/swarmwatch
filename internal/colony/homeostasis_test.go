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

func fp(v float64) *float64 { return &v }

// Grid every 10 m over an hour (7 points), stale after 15 m, band max 0.9:
//
//	t   0   10   20   30        40   50   60
//	v  .5  .95   .5  (.5 @20)  .95  .97  (.97 @50)
//	   in  out   in   in       out  out  out
func TestEvaluateBand(t *testing.T) {
	m := time.Minute
	pts := []colony.Point{{at(0), .5}, {at(10 * m), .95}, {at(20 * m), .5}, {at(40 * m), .95}, {at(50 * m), .97}}
	b := colony.Band{Name: "kv", Max: fp(0.9)}
	got := colony.EvaluateBand(b, "ep=a", pts, at(0), at(60*m), 10*m, 15*m)
	if got.Known != 7 || !near(got.InBand, 3.0/7) || got.Excursions != 2 || got.Status != "above" || got.Current != .97 ||
		got.ExcursionMS != (20*m).Milliseconds() {
		t.Errorf("band %+v", got)
	}
	// A signal that went quiet is unknown, not in band.
	got = colony.EvaluateBand(b, "", pts[:3], at(0), at(60*m), 10*m, 15*m)
	if got.Status != "unknown" || got.ExcursionMS != 0 || got.Known != 4 {
		t.Errorf("stale %+v", got)
	}
	low := colony.EvaluateBand(colony.Band{Name: "x", Min: fp(1)}, "", []colony.Point{{at(0), 0.5}}, at(0), at(0), m, m)
	if low.Status != "below" {
		t.Errorf("below %+v", low)
	}
}

func TestHomeostasisFromStore(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	h := time.Hour
	// Plan burn: 0.1 → 0.4 of the 5h window in an hour = 0.3/h, over the
	// sustainable 0.2/h.
	if err := st.AppendPlanSamples(ctx, []store.PlanSample{
		{Time: at(10 * h), Source: "statusline", AccountID: "ba_1", Window: "5h", UsedRatio: 0.1},
		{Time: at(11 * h), Source: "statusline", AccountID: "ba_1", Window: "5h", UsedRatio: 0.4},
	}); err != nil {
		t.Fatal(err)
	}
	var pts []model.MetricPoint
	for i := range 12 {
		v := 0.5
		if i >= 9 {
			v = 0.97
		}
		pts = append(pts, model.MetricPoint{Name: "vllm:kv_cache_usage_perc", Runtime: "vllm", Time: at(11*h + time.Duration(i)*5*time.Minute),
			Value: v, Labels: map[string]string{"endpoint": "gpu-a"}})
	}
	if _, err := st.WriteBatch(ctx, model.Batch{Metrics: pts}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendLedger(ctx, []model.CostRecord{{ID: "c1", SubjectKind: "turn", SubjectID: "t", TurnID: "t",
		BillingModel: model.BillingMetered, AmountUSD: 30, Start: at(11 * h), End: at(11 * h), LedgerKey: "k"}}); err != nil {
		t.Fatal(err)
	}
	now := at(12 * h)
	svc := newService(t, st, now)
	svc.Config.Timezone = "UTC"
	rep, err := svc.Homeostasis(ctx, now, 2*h)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]colony.BandSeries{}
	for _, s := range rep.Series {
		by[s.Band+"|"+s.Series] = s
	}
	if p := by["plan-burn-5h|ba_1"]; p.Status != "above" || !near(p.Current, 0.3) || p.Max == nil || !near(*p.Max, 0.2) ||
		p.Known != 13 || p.ExcursionMS != h.Milliseconds() {
		t.Errorf("plan burn %+v", p)
	}
	// Grid 10:00..12:00 every 5 m (25 points); spend 0 until 11:00, 30 from it.
	if d := by["daily-spend|"]; d.Status != "above" || d.Known != 25 || !near(d.InBand, 12.0/25) || d.ExcursionMS != h.Milliseconds() {
		t.Errorf("daily spend %+v", d)
	}
	// KV: samples 11:00..11:55; .97 from 11:45; 12:00 uses 11:55 (5 m old).
	kv := by["kv-cache|endpoint=gpu-a"]
	if kv.Status != "above" || kv.Known != 13 || !near(kv.InBand, 9.0/13) || kv.ExcursionMS != (15*time.Minute).Milliseconds() {
		t.Errorf("kv %+v", kv)
	}
	r := alert.Rule{Name: "b", Kind: alert.KindBand, Window: alert.Duration{Duration: 2 * h}, Threshold: 0.5,
		ColonyParams: alert.ColonyParams{Check: "time_in_band", Band: "kv-cache"}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	obs, _ := svc.Observe(ctx, r, now)
	if len(obs) != 1 || obs[0].Active {
		t.Errorf("kv 69%% in band, threshold 50%%: %+v", obs)
	}
	r.Check, r.Band = "excursion", ""
	obs, _ = svc.Observe(ctx, r, now)
	active := 0
	for _, o := range obs {
		if o.Active {
			active++
		}
	}
	if active != 3 { // plan burn, daily spend, kv cache
		t.Errorf("excursions %+v", obs)
	}
}
