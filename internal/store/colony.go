package store

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Colony reads (docs/brand/bee-inspired-design.md, the [sw] features):
// the cross-cutting queries the colony views need on top of the run graph,
// the Ligus rows and the ledger. It is a separate interface from Store so
// backends can add it independently; the SQLite store implements it.

// RunStation is what the colony views need to know about a run to place
// it: who did the work and, for workflow runs, which stage.
type RunStation struct {
	RunID         string `json:"run_id"`
	Runtime       string `json:"runtime"`
	AgentName     string `json:"agent_name,omitempty"`
	WorkflowRunID string `json:"workflow_run_id,omitempty"`
	StageID       string `json:"stage_id,omitempty"`
	StageKind     string `json:"stage_kind,omitempty"`   // agent | gate
	StageStatus   string `json:"stage_status,omitempty"` // normalised (rungraph.Stage*)
	StageName     string `json:"stage_name,omitempty"`   // display name, when a source has one (Ligus node name)
}

// ColonyEvent is a stored event with the run the assembler tagged it with.
type ColonyEvent struct {
	model.Event
	RunID string `json:"run_id,omitempty"`
}

// ColonyStore provides the colony views' reads.
type ColonyStore interface {
	// ColonyEdges returns run-graph edges of the given kinds (all kinds when
	// empty) whose output became ready or was claimed at or after since, and
	// every edge whose output is ready but not yet claimed.
	ColonyEdges(ctx context.Context, kinds []model.EdgeKind, since time.Time) ([]model.Edge, error)
	// RunStations returns placement facts for the given runs (missing ids
	// are skipped).
	RunStations(ctx context.Context, ids []string) (map[string]RunStation, error)
	// EventsByName returns events with one of the names and a time in
	// [from, to), oldest first; limit 0 means 10000.
	EventsByName(ctx context.Context, names []string, from, to time.Time, limit int) ([]ColonyEvent, error)
	// RunAttrValues returns, per run, the value of attribute key on the
	// run's spans or events that started or happened at or after since (the
	// latest one wins when they differ).
	RunAttrValues(ctx context.Context, key string, since time.Time) (map[string]string, error)
	// EdgesTouching returns every stored edge from or to one of the runs.
	EdgesTouching(ctx context.Context, runIDs []string) ([]model.Edge, error)
	OutcomeReader
}

// OutcomeReader lists measured outcomes (WS7 outcomes table) for the
// colony views, live source only.
type OutcomeReader interface {
	// LiveOutcomes returns outcomes with source other than offline and a
	// time at or after since, oldest first.
	LiveOutcomes(ctx context.Context, since time.Time) ([]Outcome, error)
}

// SmokerWindow is a maintenance window muting alert notifications for
// named hosts or endpoints (bee-inspired-design §10).
type SmokerWindow struct {
	ID        string    `json:"id"`
	Hosts     []string  `json:"hosts,omitempty"`
	Endpoints []string  `json:"endpoints,omitempty"`
	Rules     []string  `json:"rules,omitempty"` // empty = every rule
	Reason    string    `json:"reason,omitempty"`
	Start     time.Time `json:"start"`
	Expires   time.Time `json:"expires"`
	Ended     time.Time `json:"ended,omitzero"` // ended early
}

// Active reports whether the window mutes at t.
func (w SmokerWindow) Active(t time.Time) bool {
	return !t.Before(w.Start) && t.Before(w.Expires) && (w.Ended.IsZero() || t.Before(w.Ended))
}

// SmokerAudit is one audit entry.
type SmokerAudit struct {
	WindowID string    `json:"window_id"`
	Action   string    `json:"action"` // created | ended | expired | suppressed
	AlertID  string    `json:"alert_id,omitempty"`
	Rule     string    `json:"rule,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	At       time.Time `json:"at"`
}

// SmokerStore persists smoker windows and their audit trail.
type SmokerStore interface {
	// AddSmokerWindow inserts a window and its "created" audit entry.
	AddSmokerWindow(ctx context.Context, w SmokerWindow, at time.Time) error
	// EndSmokerWindow ends a window early (ErrNotFound if unknown or
	// already over) and audits it.
	EndSmokerWindow(ctx context.Context, id string, at time.Time) error
	// SmokerWindows lists windows that expire or ended at or after since.
	SmokerWindows(ctx context.Context, since time.Time) ([]SmokerWindow, error)
	// LogSmokerExpiries audits every window that expired by now and was not
	// audited yet; it returns their ids.
	LogSmokerExpiries(ctx context.Context, now time.Time) ([]string, error)
	AppendSmokerAudit(ctx context.Context, es []SmokerAudit) error
	// SmokerAuditLog returns the newest entries first.
	SmokerAuditLog(ctx context.Context, limit int) ([]SmokerAudit, error)
}

// TileRecord is one tile as logged: status and reason only.
type TileRecord struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// Inspection is one logged inspection.
type Inspection struct {
	ID    string       `json:"id"`
	At    time.Time    `json:"at"`
	Note  string       `json:"note,omitempty"`
	Tiles []TileRecord `json:"tiles"`
}

// InspectionStore persists the inspection log.
type InspectionStore interface {
	RecordInspection(ctx context.Context, in Inspection) error
	// Inspections returns the newest first.
	Inspections(ctx context.Context, limit int) ([]Inspection, error)
}
