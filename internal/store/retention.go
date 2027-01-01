package store

import (
	"context"
	"time"
)

// Rollup resolutions (PLAN.md WS1: 1 m and 1 h).
const (
	RollupMinute = time.Minute
	RollupHour   = time.Hour
)

// MetricRollup is one downsampled bucket of one metric series.
type MetricRollup struct {
	Name        string            `json:"name"`
	Runtime     string            `json:"runtime"`
	Labels      map[string]string `json:"labels,omitempty"`
	Resolution  time.Duration     `json:"resolution"`
	Bucket      time.Time         `json:"bucket"` // bucket start
	Temporality string            `json:"temporality,omitempty"`
	Count       int64             `json:"count"`
	Sum         float64           `json:"sum"`
	Min         float64           `json:"min"`
	Max         float64           `json:"max"`
	Last        float64           `json:"last"`
}

// Avg is the mean sample value in the bucket.
func (r MetricRollup) Avg() float64 {
	if r.Count == 0 {
		return 0
	}
	return r.Sum / float64(r.Count)
}

// RollupQuery selects rollups of one metric.
type RollupQuery struct {
	Name       string
	Resolution time.Duration // RollupMinute or RollupHour
	From, To   time.Time     // bucket start in [From, To); zero = unbounded
	Labels     map[string]string
}

// RetentionPolicy says how long each kind of data is kept. Zero keeps
// forever.
type RetentionPolicy struct {
	Raw      time.Duration // spans, events, metric points, Ligus exporter rows (default 30 days)
	Minute   time.Duration // 1 m rollups
	Hour     time.Duration // 1 h rollups
	MaxBatch int           // rows deleted per statement (default 5000)
}

// DefaultRetention is the local-tier default (DESIGN.md §7: 30-day raw
// retention plus rollups).
var DefaultRetention = RetentionPolicy{Raw: 30 * 24 * time.Hour, Minute: 90 * 24 * time.Hour, Hour: 0}

// PruneResult counts deleted rows.
type PruneResult struct {
	Spans, Events, MetricPoints, MinuteRollups, HourRollups int64
	Ligus                                                   int64 // Ligus exporter rows (turns, proposals, workflow and stage runs, edge hints, removed agents and hosts)
}

// Maintainer is implemented by stores that keep raw series locally and so
// need downsampling and retention (the SQLite tier). It is separate from
// Store so backends that delegate series to an external TSDB need not
// implement it.
type Maintainer interface {
	// RollupMetrics folds raw metric points in complete buckets of res up
	// to until into rollups, resuming from its persisted watermark, and
	// returns the number of rollup rows written.
	RollupMetrics(ctx context.Context, res time.Duration, until time.Time) (int64, error)
	// MetricRollups reads rollups ordered by bucket.
	MetricRollups(ctx context.Context, q RollupQuery) ([]MetricRollup, error)
	// Prune deletes data older than the policy allows, relative to now.
	// Raw metric points are only deleted once rolled up into hourly
	// buckets.
	Prune(ctx context.Context, p RetentionPolicy, now time.Time) (PruneResult, error)
}
