package store

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Cost is the cost engine's storage interface (PLAN.md WS3). It is kept
// apart from Store so other workstreams' fakes of Store don't have to
// implement it; backends implement both (sqlite does).
type Cost interface {
	// AppendLedger appends ledger rows, skipping rows whose id already
	// exists (replays are no-ops). It returns the number inserted. Rows
	// are never updated; corrections are new rows with Corrects set.
	AppendLedger(ctx context.Context, recs []model.CostRecord) (int, error)
	// EffectiveLedger returns the rows no other row corrects, matching f.
	EffectiveLedger(ctx context.Context, f LedgerFilter) ([]model.CostRecord, error)
	// LedgerHistory returns every row (corrected or not) with the given
	// ledger key, oldest first, for audit views.
	LedgerHistory(ctx context.Context, ledgerKey string) ([]model.CostRecord, error)

	// SessionRunTags returns the run ids the assembler tagged a session's
	// spans ("traceID/spanID" → run) and events (event id → run) with.
	SessionRunTags(ctx context.Context, ref SessionRef) (spanRun, eventRun map[string]string, err error)
	// SessionRefs lists sessions with runs ending at or after since.
	SessionRefs(ctx context.Context, since time.Time) ([]SessionRef, error)
	// RunIndex returns the runs with the given ids (missing ids skipped).
	RunIndex(ctx context.Context, ids []string) (map[string]model.Run, error)
	// MetricPointsRange returns points of the named metrics in [from, to).
	MetricPointsRange(ctx context.Context, names []string, from, to time.Time) ([]model.MetricPoint, error)

	// DeclareBillingAccount creates or updates a config-declared account
	// (ADR 0005): identifiers are recorded like sightings, and the
	// declared label/kind/plan/price source are set (config is
	// authoritative for the fields it sets; empty fields are left alone).
	DeclareBillingAccount(ctx context.Context, a model.BillingAccount, at time.Time) error
	// UpdateBillingAccount applies an admin patch.
	UpdateBillingAccount(ctx context.Context, id string, p BillingAccountPatch) error
	// MergeBillingAccount marks from as merged into into. Readers follow
	// merged_into; ledger rows are not rewritten.
	MergeBillingAccount(ctx context.Context, from, into string) error

	// AppendPlanSamples records plan-window observations (idempotent).
	AppendPlanSamples(ctx context.Context, s []PlanSample) error
	// PlanSamples returns observations in [from, to), oldest first.
	PlanSamples(ctx context.Context, from, to time.Time) ([]PlanSample, error)

	// CostCenterRules lists cost-centre rules.
	CostCenterRules(ctx context.Context) ([]CostCenterRule, error)
	// SetCostCenterRule upserts a rule; an empty CostCenter deletes it.
	SetCostCenterRule(ctx context.Context, r CostCenterRule) error

	// LedgerCursor and SetLedgerCursor persist writer progress.
	LedgerCursor(ctx context.Context, name string) (time.Time, error)
	SetLedgerCursor(ctx context.Context, name string, t time.Time) error
}

// LedgerFilter selects effective ledger rows. Zero fields don't filter.
// From/To select rows whose [start, end] overlaps [From, To).
type LedgerFilter struct {
	Runtime      string
	SessionID    string
	Host         string
	RunID        string
	BillingModel model.BillingModel
	Bucket       *string
	From, To     time.Time
	Limit        int // 0 = no limit
}

// BillingAccountPatch changes an account's admin-owned fields. Nil fields
// are left alone.
type BillingAccountPatch struct {
	Label       *string                   `json:"label,omitempty"`
	Kind        *model.BillingAccountKind `json:"kind,omitempty"`
	Plan        *string                   `json:"plan,omitempty"`
	PriceSource *string                   `json:"price_source,omitempty"`
}

// PlanSample is one plan-window observation.
type PlanSample struct {
	Time      time.Time `json:"time"`
	Source    string    `json:"source"`
	Runtime   string    `json:"runtime,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	AccountID string    `json:"account_id,omitempty"`
	Window    string    `json:"window"`
	UsedRatio float64   `json:"used_ratio"`
	ResetsAt  time.Time `json:"resets_at,omitzero"`
}

// Cost-centre rule kinds.
const (
	CostCenterByAccount = "account"
	CostCenterByAgent   = "agent"
	CostCenterByHost    = "host"
)

// CostCenterRule maps an account, agent or host to a cost centre.
type CostCenterRule struct {
	Kind       string `json:"kind"`
	Value      string `json:"value"`
	CostCenter string `json:"cost_center"`
}
