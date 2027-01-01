package alert

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Source is what rules read and where alerts are kept.
type Source interface {
	store.MetricsStore
	store.AlertStore
}

// Observation is one series a rule evaluated: whether its condition holds
// now, the value it saw and a one-line summary.
type Observation struct {
	Labels  map[string]string
	Value   float64
	Active  bool
	Summary string
}

// Notification is sent when an alert starts firing or resolves.
type Notification struct {
	Alert store.Alert `json:"alert"`
	// Muted is set when a Muter (smoker window) suppressed delivery; the
	// state change is still recorded.
	Muted bool `json:"muted,omitempty"`
}

// Notifier delivers notifications.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
	Name() string
}

// Engine evaluates rules and keeps alert state.
type Engine struct {
	Source    Source
	Rules     []Rule
	Notifiers []Notifier
	// Dispatcher, when set (and started), delivers notifications
	// asynchronously with retries instead of inline in Evaluate.
	Dispatcher *Dispatcher
	Now        func() time.Time
	Location   *time.Location // where "today" starts (default local)
	Log        *slog.Logger

	// MetricStaleness: a raw metric series with no sample this recent is
	// gone (default 10 min).
	MetricStaleness time.Duration
	// TreeWindow: trees active within it are checked for shape (default 1 h).
	TreeWindow time.Duration
	// PlanWindows feeds plan_window rules; nil leaves them idle.
	PlanWindows metrics.PlanWindowSource
	// Colony evaluates the colony rule kinds (colony.go); nil leaves them
	// idle.
	Colony ColonyObserver
	// Muter suppresses notifications inside maintenance windows (smoker
	// mode, colony.go); nil mutes nothing.
	Muter Muter

	active map[string]*store.Alert
	loaded bool
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) log() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

// ID derives an alert's id from its rule and labels.
func ID(rule string, labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte(rule))
	for _, k := range keys {
		fmt.Fprintf(h, "\x00%s=%s", k, labels[k])
	}
	return "al_" + hex.EncodeToString(h.Sum(nil)[:10])
}

// Evaluate runs every enabled rule once, persists state changes and sends
// notifications for alerts that started firing or resolved. It returns
// those notifications.
func (e *Engine) Evaluate(ctx context.Context) ([]Notification, error) {
	now := e.now()
	if !e.loaded {
		e.active = map[string]*store.Alert{}
		as, err := e.Source.Alerts(ctx, false)
		if err != nil {
			return nil, err
		}
		for i := range as {
			e.active[as[i].ID] = &as[i]
		}
		e.loaded = true
	}
	var upsert []store.Alert
	var drop []string
	var hist []store.AlertTransition
	var notes []Notification
	transition := func(a *store.Alert) {
		hist = append(hist, store.AlertTransition{AlertID: a.ID, Rule: a.Rule, Severity: a.Severity, Labels: a.Labels,
			State: a.State, Value: a.Value, Summary: a.Summary, At: now})
		notes = append(notes, Notification{Alert: *a})
	}
	ruleNames := map[string]bool{}
	for _, r := range e.Rules {
		if r.Disabled {
			continue
		}
		ruleNames[r.Name] = true
		obs, err := e.observe(ctx, r, now)
		if err != nil {
			e.log().Warn("alert rule failed", "rule", r.Name, "err", err)
			continue // keep this rule's alerts as they are
		}
		seen := map[string]bool{}
		for _, o := range obs {
			if !o.Active {
				continue
			}
			id := ID(r.Name, o.Labels)
			seen[id] = true
			a, ok := e.active[id]
			if !ok {
				a = &store.Alert{ID: id, Rule: r.Name, Severity: r.severity(), Labels: o.Labels, State: store.AlertPending,
					Threshold: r.Threshold, Since: now}
				e.active[id] = a
			}
			a.Value, a.Summary, a.LastEval, a.Severity, a.Threshold = o.Value, o.Summary, now, r.severity(), r.Threshold
			if a.State == store.AlertPending && now.Sub(a.Since) >= r.For.Duration {
				a.State, a.FiredAt = store.AlertFiring, now
				transition(a)
			}
			upsert = append(upsert, *a)
		}
		for id, a := range e.active {
			if a.Rule != r.Name || seen[id] {
				continue
			}
			switch a.State {
			case store.AlertPending:
				drop = append(drop, id)
			case store.AlertFiring:
				a.State, a.Resolved, a.LastEval = store.AlertResolved, now, now
				transition(a)
				upsert = append(upsert, *a)
			}
			delete(e.active, id)
		}
	}
	// Alerts of rules that no longer exist resolve.
	for id, a := range e.active {
		if ruleNames[a.Rule] {
			continue
		}
		if a.State == store.AlertFiring {
			a.State, a.Resolved, a.LastEval = store.AlertResolved, now, now
			a.Summary = "rule removed: " + a.Summary
			transition(a)
			upsert = append(upsert, *a)
		} else {
			drop = append(drop, id)
		}
		delete(e.active, id)
	}
	if err := e.Source.SaveAlerts(ctx, upsert, drop, hist); err != nil {
		return nil, err
	}
	for i := range notes {
		n := notes[i]
		if e.Muter != nil {
			muted, err := e.Muter.Muted(ctx, n.Alert, now)
			if err != nil {
				e.log().Warn("alert mute check failed", "alert", n.Alert.ID, "err", err)
			}
			if muted {
				notes[i].Muted = true
				continue
			}
		}
		if e.Dispatcher != nil {
			e.Dispatcher.Enqueue(n)
			continue
		}
		for _, nt := range e.Notifiers {
			nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := nt.Notify(nctx, n); err != nil {
				e.log().Warn("alert notification failed", "notifier", nt.Name(), "alert", n.Alert.ID, "err", err)
			}
			cancel()
		}
	}
	return notes, nil
}

// Run evaluates every interval until ctx is done.
func (e *Engine) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := e.Evaluate(ctx); err != nil && ctx.Err() == nil {
			e.log().Error("alert evaluation", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (e *Engine) observe(ctx context.Context, r Rule, now time.Time) ([]Observation, error) {
	switch r.Kind {
	case KindTurnRate:
		return e.turnRate(ctx, r, now)
	case KindStall:
		return e.stall(ctx, r, now)
	case KindTreeShape:
		return e.treeShape(ctx, r, now)
	case KindMetric:
		return e.metric(ctx, r, now)
	case KindDailySpend:
		return e.dailySpend(ctx, r, now)
	case KindInferenceDrop:
		return e.inferenceDrop(ctx, r, now)
	case KindPlanWindow:
		return e.planWindow(ctx, r)
	}
	if _, ok := colonyKinds[r.Kind]; ok {
		if e.Colony == nil {
			return nil, nil
		}
		return e.Colony.Observe(ctx, r, now)
	}
	return nil, fmt.Errorf("unknown kind %q", r.Kind)
}

func (e *Engine) turnRate(ctx context.Context, r Rule, now time.Time) ([]Observation, error) {
	counts, err := e.Source.TurnCounts(ctx, now.Add(-r.Window.Duration))
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, o := range r.Outcomes {
		want[o] = true
	}
	type agg struct{ total, hit int64 }
	by := map[[2]string]*agg{}
	for _, c := range counts {
		k := [2]string{c.Runtime, c.Agent}
		if by[k] == nil {
			by[k] = &agg{}
		}
		by[k].total += c.Turns
		if want[string(c.Outcome)] {
			by[k].hit += c.Turns
		}
	}
	var out []Observation
	for k, a := range by {
		if a.total == 0 || a.total < int64(r.MinTurns) {
			continue
		}
		rate := float64(a.hit) / float64(a.total)
		out = append(out, Observation{
			Labels: map[string]string{"runtime": k[0], "agent": k[1]}, Value: rate, Active: rate >= r.Threshold,
			Summary: fmt.Sprintf("agent %s (%s): %.0f%% of %d turns %s in %s (threshold %.0f%%)", orDash(k[1]), k[0], 100*rate,
				a.total, strings.Join(r.Outcomes, "/"), r.Window.Duration, 100*r.Threshold),
		})
	}
	return out, nil
}

func (e *Engine) stall(ctx context.Context, r Rule, now time.Time) ([]Observation, error) {
	runs, err := e.Source.ActiveTrees(ctx, now.Add(-24*time.Hour-r.After.Duration))
	if err != nil {
		return nil, err
	}
	var out []Observation
	for _, run := range runs {
		if run.Status != model.RunStalled {
			continue
		}
		d := now.Sub(run.End)
		out = append(out, Observation{
			Labels: map[string]string{"runtime": run.Runtime, "agent": run.AgentName, "run_id": run.ID},
			Value:  d.Seconds(), Active: d > r.After.Duration,
			Summary: fmt.Sprintf("run %s (%s, %s) stalled for %s", run.ID, orDash(run.AgentName), run.Runtime,
				d.Truncate(time.Second)),
		})
	}
	return out, nil
}

func (e *Engine) treeShape(ctx context.Context, r Rule, now time.Time) ([]Observation, error) {
	win := e.TreeWindow
	if win <= 0 {
		win = time.Hour
	}
	runs, err := e.Source.ActiveTrees(ctx, now.Add(-win))
	if err != nil {
		return nil, err
	}
	var out []Observation
	for _, t := range metrics.Shapes(runs, now.Add(-win)) {
		v := float64(t.Depth)
		if r.Shape == "fanout" {
			v = float64(t.FanOut)
		}
		out = append(out, Observation{
			Labels: map[string]string{"runtime": t.Runtime, "agent": t.Agent, "root_id": t.RootID}, Value: v, Active: v > r.Threshold,
			Summary: fmt.Sprintf("run tree %s (%s, %s): %s %d over %d (%d runs)", t.RootID, orDash(t.Agent), t.Runtime, r.Shape,
				int(v), int(r.Threshold), t.Runs),
		})
	}
	return out, nil
}

func (e *Engine) metric(ctx context.Context, r Rule, now time.Time) ([]Observation, error) {
	stale := e.MetricStaleness
	if stale <= 0 {
		stale = 10 * time.Minute
	}
	pts, err := e.Source.MetricPoints(ctx, store.MetricQuery{Name: r.Metric, Runtime: r.Runtime, Since: now.Add(-stale)})
	if err != nil {
		return nil, err
	}
	latest := map[string]model.MetricPoint{}
	for _, p := range pts {
		if !matches(p.Labels, r.Match) {
			continue
		}
		k := p.Runtime + "|" + labelKey(p.Labels)
		if cur, ok := latest[k]; !ok || !p.Time.Before(cur.Time) {
			latest[k] = p
		}
	}
	cmp := ops[r.Op]
	var out []Observation
	for _, p := range latest {
		labels := map[string]string{"source": p.Runtime}
		for k, v := range p.Labels {
			labels[k] = v
		}
		out = append(out, Observation{
			Labels: labels, Value: p.Value, Active: cmp(p.Value, r.Threshold),
			Summary: fmt.Sprintf("%s{%s} = %g (%s %g)", r.Metric, labelKey(p.Labels), p.Value, r.Op, r.Threshold),
		})
	}
	return out, nil
}

func (e *Engine) dailySpend(ctx context.Context, r Rule, now time.Time) ([]Observation, error) {
	totals, err := e.Source.CostTotals(ctx, metrics.Midnight(now, e.Location))
	if err != nil {
		return nil, err
	}
	sum := 0.0
	for _, t := range totals {
		if r.BillingModel == "" || string(t.BillingModel) == r.BillingModel {
			sum += t.AmountUSD
		}
	}
	labels := map[string]string{}
	scope := "all billing models"
	if r.BillingModel != "" {
		labels["billing_model"] = r.BillingModel
		scope = r.BillingModel
	}
	return []Observation{{Labels: labels, Value: sum, Active: sum > r.Threshold,
		Summary: fmt.Sprintf("spend today $%.2f (%s) over $%.2f", sum, scope, r.Threshold)}}, nil
}

func (e *Engine) inferenceDrop(ctx context.Context, r Rule, now time.Time) ([]Observation, error) {
	t0 := now.Add(-r.Window.Duration - r.Baseline.Duration)
	t1 := now.Add(-r.Window.Duration)
	pts, err := e.Source.MetricPoints(ctx, store.MetricQuery{Runtime: metrics.ProfileLlama, Since: t0})
	if err != nil {
		return nil, err
	}
	signal := func(h scrape.LlamaHealth) float64 {
		if r.Signal == "spec_decode_acceptance" {
			return h.SpecAcceptance
		}
		return h.PrefixCacheRatio
	}
	var out []Observation
	for ep, snaps := range metrics.LlamaSnapshots(pts) {
		// The snapshot closest to the window boundary splits baseline from
		// current.
		split := -1
		for i, s := range snaps {
			if !s.Time.After(t1) {
				split = i
			}
		}
		if split <= 0 || split >= len(snaps)-1 {
			continue // not enough samples on both sides
		}
		if scrape.Volume(&snaps[0], snaps[split], r.Signal) < r.MinVolume ||
			scrape.Volume(&snaps[split], snaps[len(snaps)-1], r.Signal) < r.MinVolume {
			continue // too little traffic in a window to judge
		}
		base := signal(scrape.Health(&snaps[0], snaps[split]))
		cur := signal(scrape.Health(&snaps[split], snaps[len(snaps)-1]))
		if base <= 0 || cur < 0 {
			continue
		}
		limit := (1 - r.Drop) * base
		out = append(out, Observation{
			Labels: map[string]string{"endpoint": ep, "signal": r.Signal}, Value: cur, Active: cur < limit,
			Summary: fmt.Sprintf("%s %s fell to %.2f over %s from %.2f (alert below %.2f)", ep, r.Signal, cur, r.Window.Duration,
				base, limit),
		})
	}
	return out, nil
}

func (e *Engine) planWindow(ctx context.Context, r Rule) ([]Observation, error) {
	if e.PlanWindows == nil {
		return nil, nil
	}
	ws, err := e.PlanWindows(ctx)
	if err != nil {
		return nil, err
	}
	var out []Observation
	for _, w := range ws {
		o := Observation{Labels: map[string]string{"plan": w.Plan, "window": w.Window}, Value: w.UsedRatio}
		resets := ""
		if !w.ResetsAt.IsZero() {
			resets = ", resets " + w.ResetsAt.Format(time.RFC3339)
		}
		if r.Forecast {
			o.Active = w.ExhaustsBeforeReset
			o.Summary = fmt.Sprintf("%s %s window at %.0f%% and forecast to run out before it resets%s", w.Plan, w.Window,
				100*w.UsedRatio, resets)
		} else {
			o.Active = w.UsedRatio >= r.Threshold
			o.Summary = fmt.Sprintf("%s %s window at %.0f%% (threshold %.0f%%)%s", w.Plan, w.Window, 100*w.UsedRatio,
				100*r.Threshold, resets)
		}
		out = append(out, o)
	}
	return out, nil
}

func matches(labels, want map[string]string) bool {
	for k, v := range want {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func labelKey(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
