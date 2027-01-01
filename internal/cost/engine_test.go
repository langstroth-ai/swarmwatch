package cost_test

import (
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func flat300(minutes int) []cost.PowerSample {
	var s []cost.PowerSample
	for m := 0; m <= minutes; m += 5 {
		s = append(s, cost.PowerSample{Time: t0.Add(time.Duration(m) * time.Minute), Watts: 300})
	}
	return s
}

// Known answers for Attribute: 300 W × 1 h, PSU 0.9, $0.20/kWh = $0.0667.
func TestAttributeKnownAnswers(t *testing.T) {
	m := cost.EnergyModel{PSUEfficiency: 0.9}
	tariff := cost.FlatTariff(0.20)
	full := 0.3 / 0.9 * 0.20
	work := func(d time.Duration) []cost.Work {
		return []cost.Work{
			{SubjectID: "a", GeneratedTokens: 300, Start: t0, End: t0.Add(d)},
			{SubjectID: "b", GeneratedTokens: 100, Start: t0, End: t0.Add(d)},
		}
	}
	for _, tc := range []struct {
		name          string
		d             time.Duration
		spread        bool
		a, b, idle    float64
		wantSpreadOut bool
	}{
		{"busy all hour", time.Hour, false, full * 3 / 4, full / 4, 0, false},
		{"idle last quarter", 45 * time.Minute, false, full * 0.75 * 3 / 4, full * 0.75 / 4, full / 4, false},
		{"idle spread", 45 * time.Minute, true, full * 3 / 4, full / 4, full / 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			att := m.Attribute(flat300(60), tariff, work(tc.d), cost.AttributeOptions{SpreadIdle: tc.spread})
			if !near(att.Total.USD, full, 1e-12) || !near(att.Total.USD, 0.0667, 0.00005) {
				t.Fatalf("total %v", att.Total.USD)
			}
			if !near(att.Busy["a"].USD, tc.a, 1e-12) || !near(att.Busy["b"].USD, tc.b, 1e-12) || !near(att.Idle.USD, tc.idle, 1e-12) {
				t.Errorf("a=%v b=%v idle=%v", att.Busy["a"].USD, att.Busy["b"].USD, att.Idle.USD)
			}
			if att.IdleSpread != tc.wantSpreadOut {
				t.Errorf("spread flag %v", att.IdleSpread)
			}
			if !tc.spread && !near(att.Busy["a"].USD+att.Busy["b"].USD+att.Idle.USD, full, 1e-12) {
				t.Error("busy + idle != total")
			}
		})
	}
}

// α/β from measured throughput: prefill 1000 tok/s, decode 50 tok/s means
// a prompt token costs 1/20 of a generated one.
func TestWeightsFromThroughput(t *testing.T) {
	w := cost.WeightsFromThroughput(1000, 50)
	if !near(w.Alpha, 0.05, 1e-12) || w.Beta != 1 {
		t.Fatalf("weights %+v", w)
	}
	split, err := cost.Split(1, []cost.Work{{SubjectID: "p", PromptUncached: 2000}, {SubjectID: "g", GeneratedTokens: 100}}, w)
	if err != nil || !near(split["p"], 0.5, 1e-12) || !near(split["g"], 0.5, 1e-12) {
		t.Errorf("split %v %v", split, err)
	}
	if d := cost.WeightsFromThroughput(0, 10); d.Alpha != 1 || d.Beta != 1 {
		t.Errorf("default %+v", d)
	}
}

// A request spanning two windows is attributed pro rata, so two adjacent
// windows sum to the one-window answer.
func TestAttributeAcrossWindows(t *testing.T) {
	m := cost.EnergyModel{PSUEfficiency: 0.9, MaxGap: 10 * time.Minute}
	tariff := cost.FlatTariff(0.20)
	s := flat300(120)
	w := []cost.Work{{SubjectID: "a", GeneratedTokens: 100, Start: t0.Add(30 * time.Minute), End: t0.Add(90 * time.Minute)},
		{SubjectID: "b", GeneratedTokens: 100, Start: t0.Add(30 * time.Minute), End: t0.Add(31 * time.Minute)}}
	one := m.Attribute(s, tariff, w, cost.AttributeOptions{})
	h1 := m.Attribute(cost.Clip(s, t0, t0.Add(time.Hour), m.MaxGap), tariff, w, cost.AttributeOptions{})
	h2 := m.Attribute(cost.Clip(s, t0.Add(time.Hour), t0.Add(2*time.Hour), m.MaxGap), tariff, w, cost.AttributeOptions{})
	for _, id := range []string{"a", "b"} {
		if !near(one.Busy[id].USD, h1.Busy[id].USD+h2.Busy[id].USD, 1e-12) {
			t.Errorf("%s: %v vs %v+%v", id, one.Busy[id].USD, h1.Busy[id].USD, h2.Busy[id].USD)
		}
	}
	if !near(one.Idle.USD, h1.Idle.USD+h2.Idle.USD, 1e-12) || !near(one.Total.USD, 2*0.3/0.9*0.2, 1e-12) {
		t.Errorf("idle/total %v %v", one.Idle, one.Total)
	}
}

func TestMaxGapStopsIntegration(t *testing.T) {
	s := append(flat300(30), cost.PowerSample{Time: t0.Add(2 * time.Hour), Watts: 300})
	m := cost.EnergyModel{PSUEfficiency: 0.9, MaxGap: 10 * time.Minute}
	if kwh := m.KWh(s); !near(kwh, 0.15/0.9, 1e-12) {
		t.Errorf("kWh %v, want only the first half hour", kwh)
	}
	if got := cost.Clip(s, t0.Add(time.Hour), t0.Add(90*time.Minute), m.MaxGap); len(got) != 0 {
		t.Errorf("clip across a gap interpolated: %v", got)
	}
}

func TestSumSeriesStepHold(t *testing.T) {
	gpu := []cost.PowerSample{{Time: t0, Watts: 200}, {Time: t0.Add(time.Minute), Watts: 250}}
	cpu := []cost.PowerSample{{Time: t0.Add(30 * time.Second), Watts: 50}, {Time: t0.Add(90 * time.Second), Watts: 60}}
	got := cost.SumSeries(gpu, cpu)
	want := []float64{250, 300, 310} // starts when both have data: 30 s, 60 s, 90 s
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i, w := range want {
		if got[i].Watts != w {
			t.Errorf("[%d] = %v, want %v", i, got[i].Watts, w)
		}
	}
}

// Seasonal, time-of-use and solar-share tariff, known answer: 1 kW from
// 15:30 to 16:30 on a summer weekday in New York, base summer $0.15,
// peak 16–21 weekdays $0.30, 25% solar at $0.
func TestTariffTOUSeasonalSolar(t *testing.T) {
	spec := cost.TariffSpec{
		Timezone: "America/New_York", USDPerKWh: 0.12, SolarShare: 0.25,
		Seasons: []cost.Season{{Name: "summer", Months: []int{6, 7, 8, 9}, USDPerKWh: 0.15,
			TimeOfUse: []cost.TOUWindow{{Name: "peak", From: "16:00", To: "21:00", Weekdays: []string{"mon", "tue", "wed", "thu", "fri"}, USDPerKWh: 0.30}}}},
	}
	tar, err := spec.Tariff()
	if err != nil {
		t.Fatal(err)
	}
	ny, _ := time.LoadLocation("America/New_York")
	start := time.Date(2026, 7, 15, 15, 30, 0, 0, ny) // Wednesday
	s := []cost.PowerSample{{Time: start, Watts: 1000}, {Time: start.Add(30 * time.Minute), Watts: 1000}, {Time: start.Add(time.Hour), Watts: 1000}}
	got := cost.EnergyModel{}.EnergyCostUSD(s, tar)
	if want := 0.5*0.15*0.75 + 0.5*0.30*0.75; !near(got, want, 1e-12) {
		t.Errorf("summer weekday = %v, want %v", got, want)
	}
	if r := tar(time.Date(2026, 7, 18, 17, 0, 0, 0, ny)); !near(r, 0.15*0.75, 1e-12) { // Saturday: no peak
		t.Errorf("saturday rate %v", r)
	}
	if r := tar(time.Date(2026, 1, 14, 17, 0, 0, 0, ny)); !near(r, 0.12*0.75, 1e-12) { // winter: base
		t.Errorf("winter rate %v", r)
	}
	wrap, _ := cost.TariffSpec{USDPerKWh: 0.2, Seasons: []cost.Season{{Months: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, USDPerKWh: 0.2,
		TimeOfUse: []cost.TOUWindow{{From: "23:00", To: "06:00", USDPerKWh: 0.08}}}}}.Tariff()
	if wrap(time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)) != 0.08 || wrap(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)) != 0.2 {
		t.Error("midnight-wrapping window")
	}
	for _, bad := range []cost.TariffSpec{{SolarShare: 2}, {Timezone: "Nowhere/City"},
		{Seasons: []cost.Season{{Months: []int{13}}}}, {Seasons: []cost.Season{{Months: []int{1}, TimeOfUse: []cost.TOUWindow{{From: "25:00", To: "01:00"}}}}}} {
		if _, err := bad.Tariff(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// The embedded LiteLLM seed prices the fixtures' models; known answer for
// claude-haiku-5-5 including 1-hour cache writes (Claude Code's own
// cost_usd for this call is 0.00275943).
func TestSeedKnownAnswer(t *testing.T) {
	var pt cost.PriceTable
	if err := pt.LoadSeed(); err != nil {
		t.Fatal(err)
	}
	info := cost.Seed()
	if len(info.Commit) != 40 || info.Models < 1000 || info.UpstreamSHA == "" {
		t.Errorf("seed info %+v", info)
	}
	p, ver, ok := pt.Lookup("claude-haiku-5-5", t0)
	if !ok || ver != cost.SeedVersionID() {
		t.Fatalf("lookup: %v %s", ok, ver)
	}
	u := model.Usage{InputTokens: 2, OutputTokens: 340, CacheReadTokens: 11383, CacheWriteTokens: 12377}
	if got := p.CostWithCacheTTL(u, 12377); !near(got, 0.00275943, 1e-10) {
		t.Errorf("haiku 5.5 call = %v, want 0.00275943", got)
	}
	if got := p.Cost(model.Usage{InputTokens: 2, OutputTokens: 5, CacheWriteTokens: 15500}); !near(got, 0.0019402, 1e-10) {
		t.Errorf("5-minute cache write call = %v, want 0.0019402", got)
	}
	// Copilot's spelling and dated names resolve to the same entry.
	for _, n := range []string{"claude-haiku-5.5", "anthropic/claude-haiku-5-5", "Claude-Haiku-5-5"} {
		if _, _, ok := pt.Lookup(n, t0); !ok {
			t.Errorf("%s not found", n)
		}
	}
	if _, _, ok := pt.Lookup("claude-haiku-4-5-20251001", t0); !ok {
		t.Error("dated name")
	}
	// Provider-specific prices (Bedrock regional uplift).
	bp, _, ok := pt.LookupProvider("us.anthropic", "claude-haiku-5-5", t0)
	if !ok || !near(bp.Input, 1.1e-7, 1e-15) {
		t.Errorf("provider lookup %+v %v", bp, ok)
	}
}

func TestOverridesMultipliersTiers(t *testing.T) {
	var pt cost.PriceTable
	if err := pt.LoadLiteLLM(strings.NewReader(`{
	  "m": {"input_cost_per_token": 1e-6, "output_cost_per_token": 2e-6, "litellm_provider": "acme",
	        "input_cost_per_token_above_200k_tokens": 2e-6, "output_cost_per_token_above_200k_tokens": 4e-6},
	  "other": {"input_cost_per_token": 1e-6, "output_cost_per_token": 1e-6, "litellm_provider": "acme"},
	  "nulls": {"input_cost_per_token": null, "output_cost_per_token": null}
	}`), "base", time.Time{}); err != nil {
		t.Fatal(err)
	}
	p, _, _ := pt.Lookup("m", t0)
	if got := p.Cost(model.Usage{InputTokens: 100_000, OutputTokens: 10}); !near(got, 0.1+2e-5, 1e-12) {
		t.Errorf("below tier %v", got)
	}
	if got := p.Cost(model.Usage{InputTokens: 150_000, CacheReadTokens: 60_000, OutputTokens: 10}); !near(got, 150_000*2e-6+10*4e-6, 1e-12) {
		t.Errorf("above tier %v", got)
	}
	// An override from March wins for its model only; history is kept.
	march := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	pt.AddOverrides("contract", march, map[string]cost.Price{"M": {Input: 5e-7, Output: 1e-6}})
	if p, ver, _ := pt.Lookup("m", t0); p.Input != 1e-6 || ver != "base" {
		t.Errorf("before override %v %s", p.Input, ver)
	}
	if p, ver, _ := pt.Lookup("m", march); p.Input != 5e-7 || ver != "contract" {
		t.Errorf("after override %v %s", p.Input, ver)
	}
	if _, ver, ok := pt.Lookup("other", march); !ok || ver != "base" {
		t.Errorf("override did not fall through: %s %v", ver, ok)
	}
	// A 20% acme discount from April.
	april := march.AddDate(0, 1, 0)
	pt.AddMultiplier(cost.Multiplier{Provider: "acme", Factor: 0.8, From: april})
	if p, _, _ := pt.Lookup("other", april); !near(p.Input, 0.8e-6, 1e-18) {
		t.Errorf("multiplier %v", p.Input)
	}
	if p, _, _ := pt.Lookup("other", march); p.Input != 1e-6 {
		t.Errorf("multiplier applied early %v", p.Input)
	}
	if _, _, ok := pt.Lookup("nulls", t0); ok {
		t.Error("null prices loaded")
	}
}

func TestPlanPeriodsAndAmortisation(t *testing.T) {
	p := cost.Plan{ID: "pro", PriceUSD: 30, AnchorDay: 15}
	s, e := p.PeriodAt(time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC))
	if !s.Equal(time.Date(2026, 2, 15, 0, 0, 0, 0, time.UTC)) || !e.Equal(time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("period %v – %v", s, e)
	}
	// Half of the Feb 15 – Mar 15 period (28 days): $15.
	if got := p.Amortised(s, s.Add(14*24*time.Hour)); !near(got, 15, 1e-9) {
		t.Errorf("amortised %v", got)
	}
	// Spanning two periods: 7 days of a 28-day period + 7 days of a 31-day one.
	from := time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC)
	if got := p.Amortised(from, from.Add(14*24*time.Hour)); !near(got, 30*7/28.0+30*7/31.0, 1e-9) {
		t.Errorf("across periods %v", got)
	}
	fixed := cost.Plan{ID: "x", PriceUSD: 10, Period: "720h"}
	if got := fixed.Amortised(t0, t0.Add(72*time.Hour)); !near(got, 1, 1e-9) {
		t.Errorf("fixed period %v", got)
	}
	alloc := cost.Allocate(10, map[string]float64{"a": 3, "b": 1, "c": 0})
	if !near(alloc["a"], 7.5, 1e-12) || !near(alloc["b"], 2.5, 1e-12) || alloc["c"] != 0 {
		t.Errorf("allocate %v", alloc)
	}
	if !near(cost.CopilotCredits(3_334_227_500), 3.3342275, 1e-12) {
		t.Error("credits")
	}
}

// Stores/runway: 10%/h burn from 40% at 10:00 runs out at 16:00; with a
// reset at 15:00 it does not exhaust first, with a reset at 18:00 it does.
func TestRunwayForecast(t *testing.T) {
	base := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	pts := []cost.UsagePoint{
		{Time: base.Add(-time.Hour), UsedRatio: 0.9}, // previous window, then a reset
		{Time: base, UsedRatio: 0.2}, {Time: base.Add(time.Hour), UsedRatio: 0.3}, {Time: base.Add(2 * time.Hour), UsedRatio: 0.4},
	}
	now := base.Add(2 * time.Hour)
	f := cost.Runway(pts, base.Add(7*time.Hour), now)
	if !near(f.BurnPerHour, 0.1, 1e-9) || !f.ExhaustAt.Equal(base.Add(8*time.Hour)) || f.ExhaustsBeforeReset || f.Samples != 3 {
		t.Errorf("forecast %+v", f)
	}
	if f := cost.Runway(pts, base.Add(10*time.Hour), now); !f.ExhaustsBeforeReset {
		t.Errorf("should exhaust before a later reset: %+v", f)
	}
	if f := cost.Runway(pts[:2], time.Time{}, now); !f.ExhaustAt.IsZero() {
		t.Errorf("one point in window gave a forecast: %+v", f)
	}
}

func TestConfigValidation(t *testing.T) {
	good := `{
	  "plans":[{"id":"p","price_usd":10,"windows":[{"name":"monthly","unit":"ai-credits","limit":300}]}],
	  "accounts":[{"key":"seat","kind":"seat","plan":"p","match":{"runtimes":["copilot-cli"]}}],
	  "tariffs":{"home":{"usd_per_kwh":0.2}},
	  "hosts":[{"name":"h","tariff":"home","power":[{"name":"w"}],"account":"seat"}],
	  "energy_window":"30m"
	}`
	c, err := cost.ParseConfig([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if w, lag := c.Window(); w != 30*time.Minute || lag != 2*time.Minute {
		t.Errorf("window %v lag %v", w, lag)
	}
	for name, bad := range map[string]string{
		"unknown field":   `{"plnas":[]}`,
		"unknown plan":    `{"accounts":[{"key":"a","plan":"nope"}]}`,
		"bad kind":        `{"accounts":[{"key":"a","kind":"free"}]}`,
		"unknown tariff":  `{"hosts":[{"name":"h","tariff":"x","power":[{"name":"w"}]}]}`,
		"no power":        `{"tariffs":{"t":{"usd_per_kwh":1}},"hosts":[{"name":"h","tariff":"t"}]}`,
		"window no limit": `{"plans":[{"id":"p","price_usd":1,"windows":[{"name":"m","unit":"ai-credits"}]}]}`,
		"raw account id":  `{"accounts":[{"key":"a","account_id":"org-123"}]}`,
		"bad period":      `{"plans":[{"id":"p","price_usd":1,"period":"fortnightly"}]}`,
	} {
		if _, err := cost.ParseConfig([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if !(cost.AccountMatch{Runtimes: []string{"copilot-cli"}, Models: []string{"claude-*"}}).Matches("copilot-cli", "", "claude-haiku-4-5-20251001") {
		t.Error("match")
	}
}
