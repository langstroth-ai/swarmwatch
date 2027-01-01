package metrics_test

import (
	"bytes"
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	pmodel "github.com/prometheus/common/model"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func parse(t *testing.T, r io.Reader) map[string]*dto.MetricFamily {
	t.Helper()
	p := expfmt.NewTextParser(pmodel.LegacyValidation)
	fams, err := p.TextToMetricFamilies(r)
	if err != nil {
		t.Fatal(err)
	}
	return fams
}

// value returns the sample of fam whose labels include want.
func value(t *testing.T, fams map[string]*dto.MetricFamily, name string, want map[string]string) float64 {
	t.Helper()
	f := fams[name]
	if f == nil {
		t.Fatalf("no family %s", name)
	}
	sum, found := 0.0, false
	for _, m := range f.GetMetric() {
		ok := true
		for k, v := range want {
			got := ""
			for _, l := range m.GetLabel() {
				if l.GetName() == k {
					got = l.GetValue()
				}
			}
			ok = ok && got == v
		}
		if !ok {
			continue
		}
		found = true
		if m.Counter != nil {
			sum += m.GetCounter().GetValue()
		} else {
			sum += m.GetGauge().GetValue()
		}
	}
	if !found {
		t.Fatalf("no %s sample with %v", name, want)
	}
	return sum
}

func llamaPoints(t *testing.T, file string, at time.Time) []model.MetricPoint {
	t.Helper()
	f, err := os.Open(testfixtures.Path("llamacpp", file))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pts, err := scrape.Parse(f, "llamacpp", "gpu-a", at)
	if err != nil {
		t.Fatal(err)
	}
	return pts
}

// scale multiplies counter samples, to fake a later scrape.
func scale(pts []model.MetricPoint, k float64, at time.Time) []model.MetricPoint {
	out := make([]model.MetricPoint, len(pts))
	for i, p := range pts {
		p.Time = at
		if p.Temporality == "cumulative" {
			p.Value *= k
		}
		out[i] = p
	}
	return out
}

func seed(t *testing.T, now time.Time) *sqlite.Store {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := pipeline.New(st, redact.Policy{}, nil)
	if err := ingest.ReplayFile(ctx, testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents), p); err != nil {
		t.Fatal(err)
	}
	first := llamaPoints(t, "metrics-spec-1slot.prom", now.Add(-4*time.Minute))
	second := scale(first, 2, now.Add(-time.Minute))
	up := model.MetricPoint{Name: "up", Runtime: "llamacpp", Time: now.Add(-time.Minute), Value: 1, Labels: map[string]string{"endpoint": "gpu-a"}}
	if err := p.Write(ctx, model.Batch{Metrics: append(append(first, second...), up)}); err != nil {
		t.Fatal(err)
	}
	midnight := metrics.Midnight(now, time.UTC)
	if err := st.AppendCost(ctx, []model.CostRecord{
		{ID: "c1", SubjectKind: "turn", SubjectID: "t1", BillingModel: model.BillingMetered, AmountUSD: 1.5, Start: midnight.Add(-time.Hour)},
		{ID: "c2", SubjectKind: "turn", SubjectID: "t2", BillingModel: model.BillingMetered, AmountUSD: 2, Start: midnight.Add(time.Hour)},
		// c3 corrects c2: the total uses 2.5, not 4.5.
		{ID: "c3", SubjectKind: "turn", SubjectID: "t2", BillingModel: model.BillingMetered, AmountUSD: 2.5, Start: midnight.Add(time.Hour), Corrects: "c2"},
		{ID: "c4", SubjectKind: "host", SubjectID: "h", BillingModel: model.BillingCompute, AmountUSD: 0.0667, Start: midnight.Add(2 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	// A stalled run, as the assembler (WS2) will mark one.
	if err := st.ReplaceGraph(ctx, store.SessionRef{Runtime: "copilot-cli", SessionID: "s"}, store.Graph{Runs: []model.Run{{
		ID: "run_stalled", RootID: "run_stalled", Runtime: "copilot-cli", SessionID: "s", Status: model.RunStalled,
		Start: now.Add(-50 * time.Minute), End: now.Add(-40 * time.Minute),
	}}}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestCollectAndExpose(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	st := seed(t, now)
	snap, err := metrics.Collect(ctx, st, now, metrics.Config{Location: time.UTC, TreeWindow: 100000 * time.Hour,
		StallLookback: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := metrics.Write(&buf, snap, "test"); err != nil {
		t.Fatal(err)
	}
	fams := parse(t, &buf)

	// Turns and runs agree with the store.
	runs, _ := st.ListRuns(ctx, store.RunFilter{Runtime: model.RuntimeClaudeCode, Limit: 1000})
	var wantTurns, wantCost float64
	var wantIn int64
	for _, r := range runs {
		wantTurns += float64(r.Turns)
		wantCost += r.Usage.CostUSD
		wantIn += r.Usage.InputTokens
	}
	if got := value(t, fams, "swarmwatch_runs", map[string]string{"runtime": "claude-code"}); got != float64(len(runs)) {
		t.Errorf("runs %v, want %d", got, len(runs))
	}
	if got := value(t, fams, "swarmwatch_run_tokens_total", map[string]string{"runtime": "claude-code", "type": "input"}); got != float64(wantIn) {
		t.Errorf("input tokens %v, want %d", got, wantIn)
	}
	if got := value(t, fams, "swarmwatch_run_cost_estimate_usd_total", map[string]string{"runtime": "claude-code"}); math.Abs(got-wantCost) > 1e-9 {
		t.Errorf("cost estimate %v, want %v", got, wantCost)
	}
	if got := value(t, fams, "swarmwatch_agent_turns_total", map[string]string{"runtime": "claude-code"}); got <= 0 {
		t.Errorf("turns %v", got)
	}
	// Two subagents under the main agent: depth 1, fan-out 2.
	if d := value(t, fams, "swarmwatch_run_tree_depth_max", map[string]string{"runtime": "claude-code"}); d != 1 {
		t.Errorf("depth %v", d)
	}
	if f := value(t, fams, "swarmwatch_run_tree_fanout_max", map[string]string{"runtime": "claude-code"}); f != 2 {
		t.Errorf("fan-out %v", f)
	}
	if s := value(t, fams, "swarmwatch_run_stalled_seconds_max", map[string]string{"runtime": "copilot-cli"}); s != 2400 {
		t.Errorf("stalled seconds %v", s)
	}

	// Ledger: a correction replaces the row it corrects; "today" starts at midnight.
	if c := value(t, fams, "swarmwatch_cost_usd_total", map[string]string{"billing_model": "metered"}); c != 4 {
		t.Errorf("metered total %v, want 4 (1.5 + corrected 2.5)", c)
	}
	if c := value(t, fams, "swarmwatch_cost_usd_today", map[string]string{"billing_model": "metered"}); c != 2.5 {
		t.Errorf("metered today %v", c)
	}
	if c := value(t, fams, "swarmwatch_cost_usd_today", map[string]string{"billing_model": "subscription"}); c != 0 {
		t.Errorf("subscription today %v", c)
	}

	// Inference health matches scrape.Health over the window.
	first := llamaPoints(t, "metrics-spec-1slot.prom", now.Add(-4*time.Minute))
	prev := scrape.SnapshotFromPoints(first, nil)
	cur := scrape.SnapshotFromPoints(scale(first, 2, now.Add(-time.Minute)), nil)
	want := scrape.Health(&prev, cur)
	ep := map[string]string{"endpoint": "gpu-a"}
	if got := value(t, fams, "swarmwatch_inference_spec_decode_acceptance", ep); want.SpecAcceptance < 0 || math.Abs(got-want.SpecAcceptance) > 1e-12 {
		t.Errorf("spec acceptance %v, want %v", got, want.SpecAcceptance)
	}
	if got := value(t, fams, "swarmwatch_inference_gen_tokens_per_second", ep); math.Abs(got-want.GenTokPerSec) > 1e-9 {
		t.Errorf("gen tok/s %v, want %v", got, want.GenTokPerSec)
	}
	if got := value(t, fams, "swarmwatch_inference_up", ep); got != 1 {
		t.Errorf("up %v", got)
	}
	if got := value(t, fams, "swarmwatch_build_info", map[string]string{"version": "test"}); got != 1 {
		t.Errorf("build info %v", got)
	}

	// Every exposed family is in the catalog with its declared labels.
	names := metrics.Names()
	for name, f := range fams {
		if !names[name] {
			t.Errorf("exposed %s is not in the catalog", name)
		}
		for _, d := range metrics.Catalog {
			if d.Name == name && len(f.GetMetric()[0].GetLabel()) != len(d.Labels) {
				t.Errorf("%s label count", name)
			}
		}
	}
}

func TestPlanWindowGauges(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	st := seed(t, now)
	src := func(context.Context) ([]metrics.PlanWindow, error) {
		return []metrics.PlanWindow{{Plan: "claude-max", Window: "7d", UsedRatio: 0.64, ResetsAt: now.Add(48 * time.Hour), ExhaustsBeforeReset: true}}, nil
	}
	snap, err := metrics.Collect(context.Background(), st, now, metrics.Config{PlanWindows: src})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := metrics.Write(&buf, snap, ""); err != nil {
		t.Fatal(err)
	}
	fams := parse(t, &buf)
	pw := map[string]string{"plan": "claude-max", "window": "7d"}
	if v := value(t, fams, "swarmwatch_plan_window_used_ratio", pw); v != 0.64 {
		t.Errorf("used %v", v)
	}
	if v := value(t, fams, "swarmwatch_plan_window_exhausts_before_reset", pw); v != 1 {
		t.Errorf("forecast %v", v)
	}
}

func TestHandler(t *testing.T) {
	st := seed(t, time.Now())
	srv := httptest.NewServer(metrics.Handler(st, metrics.Config{Version: "v"}, nil))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("status %d, type %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	fams := parse(t, resp.Body)
	if fams["swarmwatch_agent_turns_total"] == nil || fams["swarmwatch_inference_up"] == nil {
		t.Fatalf("families: %v", len(fams))
	}
}

func TestShapes(t *testing.T) {
	t0 := time.Unix(0, 0)
	runs := []model.Run{
		{ID: "r", RootID: "r", Runtime: "x", End: t0.Add(time.Hour)},
		{ID: "a", RootID: "r", ParentID: "r", End: t0},
		{ID: "b", RootID: "r", ParentID: "r", End: t0},
		{ID: "c", RootID: "r", ParentID: "r", End: t0},
		{ID: "d", RootID: "r", ParentID: "a", End: t0},
		{ID: "e", RootID: "r", ParentID: "d", End: t0},
		{ID: "old", RootID: "old", End: t0},
	}
	got := metrics.Shapes(runs, t0.Add(30*time.Minute))
	if len(got) != 1 || got[0].Depth != 3 || got[0].FanOut != 3 || got[0].Runs != 6 {
		t.Fatalf("%+v", got)
	}
}
