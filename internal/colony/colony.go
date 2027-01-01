// Package colony computes swarmwatch's bee-inspired colony views
// (docs/brand/bee-inspired-design.md, every [sw] feature): hand-off wait
// and the tremble indicator, dance scores and the hand-off matrix, role mix,
// inferred stigmergic edges, the coordinator's heartbeat, smoker windows,
// the guard view, hygiene, homeostasis bands, efficiency by binding
// constraint, stores, slack and more.
//
// swarmwatch observes; it doesn't route (DESIGN.md §2). Everything here is
// a view, a published score or an alert, never an action in a request
// path. Signals that drive a router (the dance score) come only from
// outcomes swarmwatch measures, never from what an agent says about itself,
// unless that agent's self-reports are calibrated (PLAN.md WS7).
//
// The computations are pure functions over records the store already
// holds; Service reads the store and feeds them, for the API, /metrics and
// the alert engine.
package colony

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Source is everything the colony views read. The SQLite store implements
// all of it.
type Source interface {
	store.Store
	store.LigusStore
	store.ColonyStore
	store.MetricsStore
	store.AlertStore
	store.CalibrationStore
	store.Cost
	store.SmokerStore
	store.InspectionStore
}

// Duration reads and writes as "5m" (shared with the alert config).
type Duration = alert.Duration

func dur(d time.Duration) Duration { return Duration{Duration: d} }

// Service computes the colony views from a store.
type Service struct {
	Store  Source
	Config Config
	// PlanWindows feeds stores, slack and homeostasis; nil = none tracked.
	PlanWindows metrics.PlanWindowSource
	Now         func() time.Time
	Log         *slog.Logger
}

func (s *Service) cfg() Config { return s.Config.withDefaults() }

// Samples returns every colony series for /metrics (metrics.Config.Extra).
// A view that fails is logged and skipped so the others still show.
func (s *Service) Samples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	var out []metrics.Sample
	for _, f := range s.sampleFuncs() {
		ss, err := f.fn(ctx, now)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s.log().Warn("colony metrics", "view", f.name, "err", err)
			continue
		}
		out = append(out, ss...)
	}
	return out, nil
}

type sampleFunc struct {
	name string
	fn   func(ctx context.Context, now time.Time) ([]metrics.Sample, error)
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// percentile returns the p-th percentile (0-100) of xs by nearest rank;
// xs need not be sorted. Empty input gives 0.
func percentile(xs []int64, p float64) int64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]int64(nil), xs...)
	sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
	rank := int(p/100*float64(len(c)) + 0.999999999)
	rank = max(1, min(rank, len(c)))
	return c[rank-1]
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
