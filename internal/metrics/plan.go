package metrics

import (
	"context"
	"time"
)

// PlanWindow is one subscription usage window with its forecast (DESIGN.md
// §8.2). The cost engine (PLAN.md WS3) owns the numbers and serves them at
// GET /api/v1/plan-windows; this package and the alert engine read them
// through a PlanWindowSource so they don't depend on its implementation.
type PlanWindow struct {
	Plan      string    `json:"plan"`   // plan id, e.g. claude-max
	Window    string    `json:"window"` // e.g. 5h, 7d
	UsedRatio float64   `json:"used_ratio"`
	ResetsAt  time.Time `json:"resets_at,omitzero"`
	// ExhaustsBeforeReset is the forecast: at the current burn rate the
	// window runs out before it resets.
	ExhaustsBeforeReset bool `json:"exhausts_before_reset"`
}

// PlanWindowSource returns the current plan windows. Nil means none are
// tracked.
type PlanWindowSource func(ctx context.Context) ([]PlanWindow, error)
