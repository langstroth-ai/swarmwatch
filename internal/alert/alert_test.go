package alert_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// fake serves canned aggregates; alerts persist in a real SQLite store.
type fake struct {
	alerts *sqlite.Store
	turns  []store.TurnCount
	since  time.Time // last TurnCounts window start
	runs   []model.Run
	cost   []store.CostTotal
	points []model.MetricPoint
}

func (f *fake) TurnCounts(_ context.Context, since time.Time) ([]store.TurnCount, error) {
	f.since = since
	return f.turns, nil
}
func (f *fake) RunTotals(context.Context) ([]store.RunTotal, error)              { return nil, nil }
func (f *fake) ActiveTrees(context.Context, time.Time) ([]model.Run, error)      { return f.runs, nil }
func (f *fake) CostTotals(context.Context, time.Time) ([]store.CostTotal, error) { return f.cost, nil }
func (f *fake) MetricPoints(_ context.Context, q store.MetricQuery) ([]model.MetricPoint, error) {
	var out []model.MetricPoint
	for _, p := range f.points {
		if (q.Name == "" || p.Name == q.Name) && (q.Runtime == "" || p.Runtime == q.Runtime) && !p.Time.Before(q.Since) {
			out = append(out, p)
		}
	}
	return out, nil
}
func (f *fake) SaveAlerts(ctx context.Context, u []store.Alert, d []string, h []store.AlertTransition) error {
	return f.alerts.SaveAlerts(ctx, u, d, h)
}
func (f *fake) Alerts(ctx context.Context, r bool) ([]store.Alert, error) {
	return f.alerts.Alerts(ctx, r)
}
func (f *fake) AlertHistory(ctx context.Context, n int) ([]store.AlertTransition, error) {
	return f.alerts.AlertHistory(ctx, n)
}

type recorder struct {
	mu    sync.Mutex
	notes []alert.Notification
}

func (r *recorder) Name() string { return "rec" }
func (r *recorder) Notify(_ context.Context, n alert.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notes = append(r.notes, n)
	return nil
}

func newFake(t *testing.T) *fake {
	t.Helper()
	st, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &fake{alerts: st}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func d(x time.Duration) alert.Duration { return alert.Duration{Duration: x} }

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func TestTurnRatePendingFiringResolved(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	clk := &clock{t0}
	rec := &recorder{}
	e := &alert.Engine{Source: f, Now: clk.now, Notifiers: []alert.Notifier{rec}, Rules: []alert.Rule{{
		Name: "err", Kind: alert.KindTurnRate, Outcomes: []string{"error"}, Window: d(time.Hour), MinTurns: 5,
		Threshold: 0.25, For: d(5 * time.Minute),
	}}}
	f.turns = []store.TurnCount{
		{Runtime: "claude-code", Agent: "coder", Outcome: "error", Turns: 3},
		{Runtime: "claude-code", Agent: "coder", Outcome: "success", Turns: 7},
		{Runtime: "claude-code", Agent: "docs", Outcome: "error", Turns: 2}, // below min turns
	}
	if n, err := e.Evaluate(ctx); err != nil || len(n) != 0 {
		t.Fatalf("first eval: %v %v", n, err)
	}
	if !f.since.Equal(t0.Add(-time.Hour)) {
		t.Errorf("window start %v", f.since)
	}
	as, _ := f.Alerts(ctx, false)
	if len(as) != 1 || as[0].State != store.AlertPending || as[0].Labels["agent"] != "coder" || as[0].Value != 0.3 {
		t.Fatalf("pending: %+v", as)
	}
	clk.t = t0.Add(6 * time.Minute)
	n, err := e.Evaluate(ctx)
	if err != nil || len(n) != 1 || n[0].Alert.State != store.AlertFiring || !strings.Contains(n[0].Alert.Summary, "30% of 10 turns") {
		t.Fatalf("firing: %+v %v", n, err)
	}
	clk.t = t0.Add(7 * time.Minute)
	if n, _ := e.Evaluate(ctx); len(n) != 0 {
		t.Fatalf("still firing must not renotify: %+v", n)
	}
	f.turns[0].Turns = 1
	clk.t = t0.Add(8 * time.Minute)
	n, _ = e.Evaluate(ctx)
	if len(n) != 1 || n[0].Alert.State != store.AlertResolved {
		t.Fatalf("resolved: %+v", n)
	}
	if as, _ := f.Alerts(ctx, false); len(as) != 0 {
		t.Errorf("active after resolve: %+v", as)
	}
	h, _ := f.AlertHistory(ctx, 10)
	if len(h) != 2 || h[0].State != store.AlertResolved || h[1].State != store.AlertFiring {
		t.Errorf("history: %+v", h)
	}
	if len(rec.notes) != 2 {
		t.Errorf("notifications: %d", len(rec.notes))
	}
}

func TestPendingClearsSilently(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	clk := &clock{t0}
	rec := &recorder{}
	e := &alert.Engine{Source: f, Now: clk.now, Notifiers: []alert.Notifier{rec}, Rules: []alert.Rule{{
		Name: "down", Kind: alert.KindMetric, Metric: "up", Op: "<", Threshold: 1, For: d(2 * time.Minute)}}}
	f.points = []model.MetricPoint{{Name: "up", Runtime: "llamacpp", Time: t0, Value: 0, Labels: map[string]string{"endpoint": "gpu-a"}}}
	_, _ = e.Evaluate(ctx)
	f.points = append(f.points, model.MetricPoint{Name: "up", Runtime: "llamacpp", Time: t0.Add(time.Minute), Value: 1,
		Labels: map[string]string{"endpoint": "gpu-a"}})
	clk.t = t0.Add(time.Minute)
	_, _ = e.Evaluate(ctx)
	if as, _ := f.Alerts(ctx, true); len(as) != 0 || len(rec.notes) != 0 {
		t.Fatalf("a pending alert that clears leaves nothing: %+v %+v", as, rec.notes)
	}
}

func TestEngineReloadsStateAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	rule := alert.Rule{Name: "spend", Kind: alert.KindDailySpend, Threshold: 10}
	f.cost = []store.CostTotal{{BillingModel: model.BillingMetered, AmountUSD: 12}}
	if n, _ := (&alert.Engine{Source: f, Now: func() time.Time { return t0 }, Rules: []alert.Rule{rule}}).Evaluate(ctx); len(n) != 1 {
		t.Fatal("should fire immediately (for = 0)")
	}
	// A new engine (restart) resumes the firing alert: no duplicate firing,
	// and it resolves when spend drops (next day).
	rec := &recorder{}
	e2 := &alert.Engine{Source: f, Now: func() time.Time { return t0.Add(time.Minute) }, Rules: []alert.Rule{rule}, Notifiers: []alert.Notifier{rec}}
	if n, _ := e2.Evaluate(ctx); len(n) != 0 {
		t.Fatalf("restart re-fired: %+v", n)
	}
	f.cost = nil
	if n, _ := e2.Evaluate(ctx); len(n) != 1 || n[0].Alert.State != store.AlertResolved {
		t.Fatalf("resolve after restart: %+v", n)
	}
	// Removing a rule resolves its alerts.
	f.cost = []store.CostTotal{{BillingModel: model.BillingMetered, AmountUSD: 12}}
	_, _ = e2.Evaluate(ctx)
	e2.Rules = nil
	if n, _ := e2.Evaluate(ctx); len(n) != 1 || n[0].Alert.State != store.AlertResolved {
		t.Fatalf("removed rule: %+v", n)
	}
}

func TestStallTreeShapeAndPlanWindows(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	f.runs = []model.Run{
		{ID: "root", RootID: "root", Runtime: "ligus", AgentName: "lead", Status: model.RunOpen, End: t0},
		{ID: "a", RootID: "root", ParentID: "root", Status: model.RunStalled, Runtime: "ligus", AgentName: "coder", End: t0.Add(-45 * time.Minute)},
		{ID: "b", RootID: "root", ParentID: "root", Status: model.RunStalled, Runtime: "ligus", End: t0.Add(-10 * time.Minute)},
		{ID: "c", RootID: "root", ParentID: "root", End: t0},
	}
	plans := []metrics.PlanWindow{
		{Plan: "claude-max", Window: "5h", UsedRatio: 0.82},
		{Plan: "claude-max", Window: "7d", UsedRatio: 0.5, ExhaustsBeforeReset: true},
	}
	e := &alert.Engine{Source: f, Now: func() time.Time { return t0 },
		PlanWindows: func(context.Context) ([]metrics.PlanWindow, error) { return plans, nil },
		Rules: []alert.Rule{
			{Name: "stall", Kind: alert.KindStall, After: d(30 * time.Minute)},
			{Name: "fan", Kind: alert.KindTreeShape, Shape: "fanout", Threshold: 2},
			{Name: "deep", Kind: alert.KindTreeShape, Shape: "depth", Threshold: 2},
			{Name: "p80", Kind: alert.KindPlanWindow, Threshold: 0.8},
			{Name: "p95", Kind: alert.KindPlanWindow, Threshold: 0.95},
			{Name: "exhaust", Kind: alert.KindPlanWindow, Forecast: true},
		}}
	n, err := e.Evaluate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]map[string]string{}
	for _, x := range n {
		got[x.Alert.Rule] = append(got[x.Alert.Rule], x.Alert.Labels)
	}
	if len(got["stall"]) != 1 || got["stall"][0]["run_id"] != "a" {
		t.Errorf("stall: %+v", got["stall"])
	}
	if len(got["fan"]) != 1 || got["fan"][0]["root_id"] != "root" || len(got["deep"]) != 0 {
		t.Errorf("shape: %+v", got)
	}
	if len(got["p80"]) != 1 || got["p80"][0]["window"] != "5h" || len(got["p95"]) != 0 {
		t.Errorf("plan threshold: %+v", got)
	}
	if len(got["exhaust"]) != 1 || got["exhaust"][0]["window"] != "7d" {
		t.Errorf("plan forecast: %+v", got["exhaust"])
	}
	// Without a plan source the rules are idle, not failing.
	e2 := &alert.Engine{Source: newFake(t), Now: func() time.Time { return t0 }, Rules: []alert.Rule{{Name: "p80", Kind: alert.KindPlanWindow, Threshold: 0.8}}}
	if n, err := e2.Evaluate(ctx); err != nil || len(n) != 0 {
		t.Errorf("idle plan rule: %v %v", n, err)
	}
}

func llama(at time.Time, cached, prompt, draft, accepted float64) []model.MetricPoint {
	l := map[string]string{"endpoint": "gpu-a"}
	mk := func(name string, v float64) model.MetricPoint {
		return model.MetricPoint{Name: name, Runtime: "llamacpp", Time: at, Value: v, Temporality: "cumulative", Labels: l}
	}
	return []model.MetricPoint{
		mk("llamacpp:prompt_tokens_cached_total", cached), mk("llamacpp:prompt_tokens_total", prompt),
		mk("llamacpp:spec_decode_num_draft_tokens_total", draft), mk("llamacpp:spec_decode_num_accepted_tokens_total", accepted),
	}
}

func TestInferenceDrop(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	// Baseline (2h ago → 15m ago): 800 cached, 200 uncached prompt tokens:
	// hit ratio 0.8; acceptance 700/1000. Last 15m: 100 cached, 900
	// uncached: 0.1; acceptance 600/1000 (a 14% drop, under the 30% limit).
	f.points = append(f.points, llama(t0.Add(-2*time.Hour), 0, 0, 0, 0)...)
	f.points = append(f.points, llama(t0.Add(-15*time.Minute), 800, 200, 1000, 700)...)
	f.points = append(f.points, llama(t0, 900, 1100, 2000, 1300)...)
	e := &alert.Engine{Source: f, Now: func() time.Time { return t0 }, Rules: []alert.Rule{
		{Name: "prefix", Kind: alert.KindInferenceDrop, Signal: "prefix_cache_hit_ratio", Window: d(15 * time.Minute), Baseline: d(2 * time.Hour), Drop: 0.5},
		{Name: "spec", Kind: alert.KindInferenceDrop, Signal: "spec_decode_acceptance", Window: d(15 * time.Minute), Baseline: d(2 * time.Hour), Drop: 0.3},
	}}
	n, err := e.Evaluate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(n) != 1 || n[0].Alert.Rule != "prefix" || n[0].Alert.Labels["endpoint"] != "gpu-a" {
		t.Fatalf("drops: %+v", n)
	}
	if v := n[0].Alert.Value; v < 0.0999 || v > 0.1001 {
		t.Errorf("current ratio %v", v)
	}
}

// A window with too few tokens behind the ratio doesn't count: one short
// request on an idle card is not a drop.
func TestInferenceDropNeedsVolume(t *testing.T) {
	rule := alert.Rule{Name: "spec", Kind: alert.KindInferenceDrop, Signal: "spec_decode_acceptance", Window: d(15 * time.Minute),
		Baseline: d(2 * time.Hour), Drop: 0.3}
	for _, tc := range []struct {
		min  float64
		want int
	}{{0, 1}, {500, 0}} {
		f := newFake(t)
		// Baseline: acceptance 700/1000. Last 15m: 10 of 90 drafted (0.11).
		f.points = append(f.points, llama(t0.Add(-2*time.Hour), 0, 0, 0, 0)...)
		f.points = append(f.points, llama(t0.Add(-15*time.Minute), 800, 200, 1000, 700)...)
		f.points = append(f.points, llama(t0, 800, 200, 1090, 710)...)
		rule.MinVolume = tc.min
		e := &alert.Engine{Source: f, Now: func() time.Time { return t0 }, Rules: []alert.Rule{rule}}
		n, err := e.Evaluate(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(n) != tc.want {
			t.Errorf("min_volume %v: %d notifications, want %d", tc.min, len(n), tc.want)
		}
	}
}

func TestWebhookAndNtfy(t *testing.T) {
	var mu sync.Mutex
	got := map[string]*http.Request{}
	bodies := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[r.URL.Path], bodies[r.URL.Path] = r, string(b)
		mu.Unlock()
	}))
	defer srv.Close()
	a := store.Alert{ID: "al_1", Rule: "target-down", Severity: alert.SeverityCritical, State: store.AlertFiring, Summary: "up{endpoint=gpu-a} = 0"}
	ctx := context.Background()
	if err := (alert.Webhook{URL: srv.URL + "/hook"}).Notify(ctx, alert.Notification{Alert: a}); err != nil {
		t.Fatal(err)
	}
	if err := (alert.Ntfy{URL: srv.URL + "/topic", Token: "tk"}).Notify(ctx, alert.Notification{Alert: a}); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Version int         `json:"version"`
		State   string      `json:"state"`
		Alert   store.Alert `json:"alert"`
	}
	if err := json.Unmarshal([]byte(bodies["/hook"]), &payload); err != nil || payload.State != "firing" || payload.Alert.ID != "al_1" ||
		got["/hook"].Header.Get("Content-Type") != "application/json" {
		t.Errorf("webhook: %s %v", bodies["/hook"], err)
	}
	n := got["/topic"]
	if bodies["/topic"] != a.Summary || n.Header.Get("Priority") != "high" || n.Header.Get("Title") != "swarmwatch: target-down" ||
		n.Header.Get("Authorization") != "Bearer tk" {
		t.Errorf("ntfy: %q %v", bodies["/topic"], n.Header)
	}
	a.State = store.AlertResolved
	_ = (alert.Ntfy{URL: srv.URL + "/topic"}).Notify(ctx, alert.Notification{Alert: a})
	if h := got["/topic"].Header; h.Get("Tags") != "white_check_mark" || !strings.HasSuffix(h.Get("Title"), "resolved") {
		t.Errorf("ntfy resolved: %v", h)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer bad.Close()
	if err := (alert.Webhook{URL: bad.URL}).Notify(ctx, alert.Notification{Alert: a}); err == nil {
		t.Error("non-2xx should be an error")
	}
}

func TestConfig(t *testing.T) {
	for _, r := range alert.DefaultRules() {
		if err := r.Validate(); err != nil {
			t.Errorf("default %s: %v", r.Name, err)
		}
	}
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "a.json")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c, err := alert.LoadConfig(write(`{"rules":[{"name":"x","kind":"stall","after":"10m","for":"1m"}],"ntfy":["https://ntfy.example/t"],"webhooks":["https://hooks.example/a"]}`))
	if err != nil || len(c.Rules) != 1 || c.Rules[0].After.Duration != 10*time.Minute || len(c.Notifiers()) != 2 {
		t.Fatalf("load: %+v %v", c, err)
	}
	if c, _ := alert.LoadConfig(write(`{"ntfy":["https://ntfy.example/t"]}`)); len(c.Rules) != len(alert.DefaultRules()) {
		t.Error("no rules means the defaults")
	}
	for _, bad := range []string{
		`{"rules":[{"name":"x","kind":"nope"}]}`,
		`{"rules":[{"name":"x","kind":"metric","metric":"up","op":"~"}]}`,
		`{"rules":[{"name":"x","kind":"stall","after":"10m"},{"name":"x","kind":"stall","after":"1m"}]}`,
		`{"rules":[], "typo": 1}`,
		`{"rules":[{"name":"x","kind":"stall","after":"ten"}]}`,
	} {
		if _, err := alert.LoadConfig(write(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// The Prometheus rule file only references metrics swarmwatch exposes (or,
// for metric rules, the source's own metric).
func TestPromRules(t *testing.T) {
	out := alert.PromRules(alert.DefaultRules())
	names := metrics.Names()
	var exprs strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "expr:") {
			exprs.WriteString(line)
		}
	}
	for _, m := range regexp.MustCompile(`swarmwatch_[a-z0-9_]+`).FindAllString(exprs.String(), -1) {
		if !names[m] {
			t.Errorf("rule file uses unknown metric %s", m)
		}
	}
	for _, want := range []string{"alert: SwarmwatchAgentErrorRate", `for: 2m`, "severity: critical", "vllm:kv_cache_usage_perc > 0.95",
		"swarmwatch_plan_window_exhausts_before_reset == 1", "offset 15m", `up < 1`} {
		if !strings.Contains(out, want) {
			t.Errorf("rule file lacks %q:\n%s", want, out)
		}
	}
	for _, want := range alert.SelfRuleNames() {
		if !strings.Contains(out, "alert: "+want) {
			t.Errorf("rule file lacks the self-health rule %s", want)
		}
	}
	if strings.Count(out, "- alert:") != len(alert.DefaultRules())+len(alert.SelfRuleNames()) {
		t.Errorf("every default rule exports")
	}
}
