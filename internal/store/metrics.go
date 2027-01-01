package store

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Aggregates for Prometheus exposition and alert rules (PLAN.md WS6). They
// are a separate interface from Store so backends can add them
// independently; the SQLite store implements both.

// TurnCount is the number of turns of one agent with one outcome.
type TurnCount struct {
	Runtime string        `json:"runtime"`
	Agent   string        `json:"agent"`
	Outcome model.Outcome `json:"outcome"` // "" = not classified yet
	Turns   int64         `json:"turns"`
}

// RunTotal aggregates runs of one runtime, agent and status.
type RunTotal struct {
	Runtime   string      `json:"runtime"`
	Agent     string      `json:"agent"`
	Status    string      `json:"status"`
	Runs      int64       `json:"runs"`
	Roots     int64       `json:"roots"`
	Turns     int64       `json:"turns"`
	ToolCalls int64       `json:"tool_calls"`
	Usage     model.Usage `json:"usage"` // runtime-reported tokens and cost estimate
}

// CostTotal is ledger spend of one billing model.
type CostTotal struct {
	BillingModel model.BillingModel `json:"billing_model"`
	AmountUSD    float64            `json:"amount_usd"`
}

// MetricQuery selects raw metric points.
type MetricQuery struct {
	Runtime string // "" = any
	Name    string // "" = any
	Since   time.Time
	Limit   int // 0 = backend default
}

// MetricsStore provides the aggregates behind /metrics and alert rules.
type MetricsStore interface {
	// TurnCounts counts turns (invoke_agent spans) that started at or after
	// since (zero = all time) by runtime, agent and outcome. A span with
	// status error and no outcome counts as error.
	TurnCounts(ctx context.Context, since time.Time) ([]TurnCount, error)
	// RunTotals aggregates all runs by runtime, agent name and status.
	RunTotals(ctx context.Context) ([]RunTotal, error)
	// ActiveTrees returns every run of each tree with activity (a run
	// ending) at or after since.
	ActiveTrees(ctx context.Context, since time.Time) ([]model.Run, error)
	// CostTotals sums the ledger by billing model for rows starting at or
	// after since (zero = all time). A row corrected by a later row is
	// replaced by it, not added to it.
	CostTotals(ctx context.Context, since time.Time) ([]CostTotal, error)
	// MetricPoints returns raw points, oldest first.
	MetricPoints(ctx context.Context, q MetricQuery) ([]model.MetricPoint, error)
}

// AlertState is an alert's lifecycle state.
type AlertState string

// Alert states.
const (
	AlertPending  AlertState = "pending"
	AlertFiring   AlertState = "firing"
	AlertResolved AlertState = "resolved"
)

// Alert is one alert instance: a rule firing for one set of labels.
type Alert struct {
	ID        string            `json:"id"` // hash of rule + labels
	Rule      string            `json:"rule"`
	Severity  string            `json:"severity"`
	Labels    map[string]string `json:"labels,omitempty"`
	State     AlertState        `json:"state"`
	Value     float64           `json:"value"`
	Threshold float64           `json:"threshold"`
	Summary   string            `json:"summary"`
	Since     time.Time         `json:"since"`               // condition first true
	FiredAt   time.Time         `json:"fired_at,omitempty"`  // became firing
	Resolved  time.Time         `json:"resolved,omitempty"`  // condition cleared
	LastEval  time.Time         `json:"last_eval,omitempty"` // last evaluation that saw it
}

// AlertTransition is one history entry: an alert entering a state.
type AlertTransition struct {
	AlertID  string            `json:"alert_id"`
	Rule     string            `json:"rule"`
	Severity string            `json:"severity"`
	Labels   map[string]string `json:"labels,omitempty"`
	State    AlertState        `json:"state"`
	Value    float64           `json:"value"`
	Summary  string            `json:"summary"`
	At       time.Time         `json:"at"`
}

// AlertStore persists alert state and history.
type AlertStore interface {
	// SaveAlerts upserts alert rows, deletes the ids in drop (pending alerts
	// whose condition cleared before they fired) and appends history, in
	// one transaction.
	SaveAlerts(ctx context.Context, upsert []Alert, drop []string, history []AlertTransition) error
	// Alerts lists alerts, firing and pending first; resolved ones only
	// when includeResolved.
	Alerts(ctx context.Context, includeResolved bool) ([]Alert, error)
	// AlertHistory returns the newest transitions first.
	AlertHistory(ctx context.Context, limit int) ([]AlertTransition, error)
}
