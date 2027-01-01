package cost_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

// Phase-1 acceptance 6: 300 W for 1 h at $0.20/kWh with PSU efficiency 0.9
// costs $0.0667, and two turns with a 3:1 token weight split it 3:1.
func TestEnergyAcceptance(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	samples := []cost.PowerSample{{Time: t0, Watts: 300}, {Time: t0.Add(30 * time.Minute), Watts: 300}, {Time: t0.Add(time.Hour), Watts: 300}}
	m := cost.EnergyModel{PSUEfficiency: 0.9}
	usd := m.EnergyCostUSD(samples, cost.FlatTariff(0.20))
	if !near(usd, 0.0667, 0.00005) {
		t.Fatalf("cost = %.5f, want 0.0667", usd)
	}
	if kwh := m.KWh(samples); !near(kwh, 0.3/0.9, 1e-9) {
		t.Errorf("kWh = %.5f", kwh)
	}
	split, err := cost.Split(usd, []cost.Work{
		{SubjectID: "turn-a", GeneratedTokens: 300},
		{SubjectID: "turn-b", GeneratedTokens: 100},
	}, cost.SplitWeights{})
	if err != nil {
		t.Fatal(err)
	}
	if !near(split["turn-a"]/split["turn-b"], 3, 1e-9) || !near(split["turn-a"]+split["turn-b"], usd, 1e-12) {
		t.Errorf("split %v", split)
	}
	if _, err := cost.Split(1, nil, cost.SplitWeights{}); !errors.Is(err, cost.ErrNoWork) {
		t.Errorf("empty split err = %v", err)
	}
}

const litellmExcerpt = `{
 "sample_spec": {"input_cost_per_token": 0},
 "example-model": {"input_cost_per_token": 1e-6, "output_cost_per_token": 5e-6,
   "cache_read_input_token_cost": 1e-7, "cache_creation_input_token_cost": 1.25e-6, "litellm_provider": "example"}
}`

func TestPriceTableEffectiveDating(t *testing.T) {
	var pt cost.PriceTable
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := pt.LoadLiteLLM(strings.NewReader(litellmExcerpt), "v1", t0); err != nil {
		t.Fatal(err)
	}
	pt.Add("v2", t0.AddDate(0, 6, 0), map[string]cost.Price{"example-model": {Input: 2e-6, Output: 10e-6}})
	u := model.Usage{InputTokens: 1000, OutputTokens: 100, CacheReadTokens: 10000, CacheWriteTokens: 0}

	old, ok := pt.Metered("run", "r1", "provider/Example-Model-20260101", u, t0.AddDate(0, 1, 0))
	if !ok {
		t.Fatal("lookup failed")
	}
	if want := 1000*1e-6 + 100*5e-6 + 10000*1e-7; !near(old.AmountUSD, want, 1e-12) || old.Source != "price-table:v1" {
		t.Errorf("v1 cost %v (%s), want %v", old.AmountUSD, old.Source, want)
	}
	cur, _ := pt.Metered("run", "r1", "example-model", u, t0.AddDate(0, 7, 0))
	if cur.Source != "price-table:v2" || near(cur.AmountUSD, old.AmountUSD, 1e-12) {
		t.Errorf("v2 not applied: %+v", cur)
	}
	if _, ok := pt.Metered("run", "r1", "unknown", u, t0); ok {
		t.Error("unknown model priced")
	}
}
