// Package metrics exposes swarmwatch's aggregates in the Prometheus text
// format on the API listener's /metrics (DESIGN.md §9, PLAN.md WS6), so any
// Prometheus-compatible stack can chart and alert on agents, runs, cost and
// inference health. It reads only from the store; Collect returns a
// Snapshot that the alert engine evaluates too, so a panel and an alert on
// the same signal agree.
package metrics

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Source is what Collect reads.
type Source interface {
	store.MetricsStore
}

// Config tunes Collect.
type Config struct {
	// TreeWindow: trees with a run ending within it count as active for the
	// depth, fan-out and stall gauges (default 1 h).
	TreeWindow time.Duration
	// StallLookback: stalled runs whose last activity is older than this
	// are no longer reported (default 24 h).
	StallLookback time.Duration
	// HealthWindow: scrape samples within it feed the inference-health
	// gauges; rates are over the window (default 5 min).
	HealthWindow time.Duration
	// Location is where "today" starts at midnight (default local time).
	Location *time.Location
	// Version is reported by swarmwatch_build_info.
	Version string
	// PlanWindows, when set, feeds the plan-window gauges.
	PlanWindows PlanWindowSource
	// Extra, when set, adds samples of catalog families other packages
	// compute (the colony views, extra.go).
	Extra ExtraSource
}

func (c Config) withDefaults() Config {
	if c.TreeWindow <= 0 {
		c.TreeWindow = time.Hour
	}
	if c.StallLookback <= 0 {
		c.StallLookback = 24 * time.Hour
	}
	if c.HealthWindow <= 0 {
		c.HealthWindow = 5 * time.Minute
	}
	if c.Location == nil {
		c.Location = time.Local
	}
	return c
}

// TreeShape is one active run tree's shape.
type TreeShape struct {
	RootID  string `json:"root_id"`
	Runtime string `json:"runtime"`
	Agent   string `json:"agent"`
	Runs    int    `json:"runs"`
	Depth   int    `json:"depth"`   // edges from the root to the deepest run (a lone root is 0)
	FanOut  int    `json:"fan_out"` // most children of any one run
}

// StalledRun is a run the assembler marked stalled.
type StalledRun struct {
	Run model.Run     `json:"run"`
	For time.Duration `json:"for_ns"`
}

// Snapshot is everything /metrics shows at one instant.
type Snapshot struct {
	At        time.Time
	Turns     []store.TurnCount
	Runs      []store.RunTotal
	Trees     []TreeShape
	Stalled   []StalledRun
	Cost      []store.CostTotal
	CostToday []store.CostTotal
	Health    []EndpointHealth
	Plans     []PlanWindow
	Alerts    []store.Alert
	Extra     []Sample
}

// Collect gathers a snapshot at now. Alerts are read when src also
// implements store.AlertStore.
func Collect(ctx context.Context, src Source, now time.Time, cfg Config) (Snapshot, error) {
	cfg = cfg.withDefaults()
	s := Snapshot{At: now}
	var err error
	if s.Turns, err = src.TurnCounts(ctx, time.Time{}); err != nil {
		return s, err
	}
	if s.Runs, err = src.RunTotals(ctx); err != nil {
		return s, err
	}
	lookback := max(cfg.TreeWindow, cfg.StallLookback)
	runs, err := src.ActiveTrees(ctx, now.Add(-lookback))
	if err != nil {
		return s, err
	}
	s.Trees = Shapes(runs, now.Add(-cfg.TreeWindow))
	for _, r := range runs {
		if r.Status == model.RunStalled && now.Sub(r.End) <= cfg.StallLookback {
			s.Stalled = append(s.Stalled, StalledRun{Run: r, For: now.Sub(r.End)})
		}
	}
	if s.Cost, err = src.CostTotals(ctx, time.Time{}); err != nil {
		return s, err
	}
	if s.CostToday, err = src.CostTotals(ctx, Midnight(now, cfg.Location)); err != nil {
		return s, err
	}
	if s.Health, err = InferenceHealth(ctx, src, now, cfg.HealthWindow); err != nil {
		return s, err
	}
	if cfg.PlanWindows != nil {
		if s.Plans, err = cfg.PlanWindows(ctx); err != nil {
			return s, err
		}
	}
	if as, ok := src.(store.AlertStore); ok {
		if s.Alerts, err = as.Alerts(ctx, false); err != nil {
			return s, err
		}
	}
	if cfg.Extra != nil {
		if s.Extra, err = cfg.Extra(ctx, now); err != nil {
			return s, err
		}
	}
	return s, nil
}

// Midnight returns the start of now's day in loc.
func Midnight(now time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

// Shapes computes depth and fan-out of every tree in runs that has a run
// ending at or after since. It is pure.
func Shapes(runs []model.Run, since time.Time) []TreeShape {
	byRoot := map[string][]model.Run{}
	for _, r := range runs {
		byRoot[r.RootID] = append(byRoot[r.RootID], r)
	}
	var out []TreeShape
	for root, rs := range byRoot {
		active := false
		children := map[string]int{}
		parent := map[string]string{}
		ts := TreeShape{RootID: root, Runs: len(rs)}
		for _, r := range rs {
			if !r.End.Before(since) {
				active = true
			}
			if r.ParentID != "" {
				children[r.ParentID]++
				parent[r.ID] = r.ParentID
			}
			if r.ID == root {
				ts.Runtime, ts.Agent = r.Runtime, r.AgentName
			}
		}
		if !active {
			continue
		}
		for _, n := range children {
			ts.FanOut = max(ts.FanOut, n)
		}
		for _, r := range rs {
			d, id := 0, r.ID
			for parent[id] != "" && d <= len(rs) {
				id = parent[id]
				d++
			}
			ts.Depth = max(ts.Depth, d)
		}
		if ts.Runtime == "" && len(rs) > 0 {
			ts.Runtime = rs[0].Runtime
		}
		out = append(out, ts)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RootID < out[j].RootID })
	return out
}
