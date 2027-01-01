// Package retention runs the local tier's background maintenance: metric
// rollups (1 m and 1 h buckets) and deletion of data past its retention
// (DESIGN.md §7, ADR 0004: "WS1 must add downsampled rollups and a
// retention job before scraping is on by default").
package retention

import (
	"context"
	"log/slog"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Runner rolls up and prunes on an interval.
type Runner struct {
	Store  store.Maintainer
	Policy store.RetentionPolicy
	// Every is the pass interval (default 1 minute).
	Every time.Duration
	// Lag holds back rollups so late samples (OTLP delta exports arrive up
	// to an export interval late) land before their bucket is folded
	// (default 2 minutes).
	Lag time.Duration
	Log *slog.Logger
	// Now is the clock (tests).
	Now func() time.Time
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Once runs one maintenance pass: 1 m and 1 h rollups up to now-Lag, then
// pruning.
func (r *Runner) Once(ctx context.Context) (store.PruneResult, error) {
	lag := r.Lag
	if lag <= 0 {
		lag = 2 * time.Minute
	}
	now := r.now()
	for _, res := range []time.Duration{store.RollupMinute, store.RollupHour} {
		if _, err := r.Store.RollupMetrics(ctx, res, now.Add(-lag)); err != nil {
			return store.PruneResult{}, err
		}
	}
	return r.Store.Prune(ctx, r.Policy, now)
}

// Run calls Once every interval until ctx is done.
func (r *Runner) Run(ctx context.Context) {
	every := r.Every
	if every <= 0 {
		every = time.Minute
	}
	log := r.Log
	if log == nil {
		log = slog.Default()
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		res, err := r.Once(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("retention pass failed", "err", err)
		case res != store.PruneResult{}:
			log.Info("retention pass", "spans", res.Spans, "events", res.Events, "metric_points", res.MetricPoints,
				"rollups_1m", res.MinuteRollups, "rollups_1h", res.HourRollups, "ligus_rows", res.Ligus)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
