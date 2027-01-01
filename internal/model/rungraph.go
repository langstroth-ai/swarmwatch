package model

import "time"

// This file holds the run-graph records added in phase 1 (PLAN.md WS2):
// turns, cross-session link keys, per-run state and stalls. They are
// derived by internal/rungraph and stored next to runs and edges.

// TriggerKind is what started a turn (DESIGN.md §5.3).
type TriggerKind string

// Trigger kinds.
const (
	TriggerUnknown      TriggerKind = ""
	TriggerUser         TriggerKind = "user"         // a human prompt
	TriggerAgent        TriggerKind = "agent"        // another agent's output (hand-off)
	TriggerSpawn        TriggerKind = "spawn"        // a parent agent's tool call (subagent)
	TriggerWorkflow     TriggerKind = "workflow"     // a workflow stage
	TriggerNotification TriggerKind = "notification" // a runtime follow-up, e.g. a background subagent finished
)

// Turn is one request → reply cycle of one run (DESIGN.md §5.1, §5.3).
// Timings are nil when the source did not report enough to derive them;
// zero means "measured as zero".
type Turn struct {
	ID          string      `json:"id"`
	RunID       string      `json:"run_id"`
	Runtime     string      `json:"runtime"`
	SessionID   string      `json:"session_id,omitempty"`
	AgentName   string      `json:"agent_name,omitempty"`
	Seq         int         `json:"seq"` // 1-based order within the run
	TriggerID   string      `json:"trigger_id,omitempty"`
	TriggerKind TriggerKind `json:"trigger_kind,omitempty"`
	OutputID    string      `json:"output_id,omitempty"` // id of the message the turn produced, when the source has one
	// Open is true while the turn has not completed. An open turn's outcome
	// is decided by the stall evaluator (abandoned, timeout), not assembly.
	Open      bool    `json:"open,omitempty"`
	Outcome   Outcome `json:"outcome,omitempty"`
	ErrorType string  `json:"error_type,omitempty"`
	// RetryOf is the id of an earlier turn of the same run that answered the
	// same trigger and was removed or regenerated.
	RetryOf string `json:"retry_of,omitempty"`
	HostID  string `json:"host_id,omitempty"`
	// Host is the machine name (swarmwatch.host.name, else host.name,
	// else HostID) for display and filtering; HostID stays the liveness
	// key. HostSource is how it was decided (HostSource*).
	Host       string `json:"host,omitempty"`
	HostSource string `json:"host_source,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"` // inference endpoint of its model calls, when known

	TriggeredAt  time.Time `json:"triggered_at,omitzero"`
	Start        time.Time `json:"start,omitzero"`
	End          time.Time `json:"end,omitzero"`
	LastProgress time.Time `json:"last_progress,omitzero"`

	QueueMS         *int64 `json:"queue_ms,omitempty"`
	StartMS         *int64 `json:"start_ms,omitempty"`
	TTFTMS          *int64 `json:"ttft_ms,omitempty"`
	BlockedOnUserMS *int64 `json:"blocked_on_user_ms,omitempty"`
	DurationMS      *int64 `json:"duration_ms,omitempty"`
	// QueueEvidence says where QueueMS came from: "explicit" (the source
	// reported trigger and claim times) or "inferred" (the turn's model call
	// overlapped an endpoint window with deferred requests).
	QueueEvidence Evidence `json:"queue_evidence,omitempty"`

	ToolCalls  int   `json:"tool_calls"`
	ModelCalls int   `json:"model_calls"`
	Usage      Usage `json:"usage"`
}

// Link roles.
const (
	LinkProvides = "provides" // the run offers the key (an output, an external run id, a stage)
	LinkNeeds    = "needs"    // the run refers to the key (its trigger, its parent, its dependency)
)

// RunLink is one cross-run reference emitted by assembly. A second pass
// matches needs against provides by key, across sessions, and turns each
// match into an edge (docs/adr/0003, PLAN.md WS2).
//
// Keys are namespaced: "run:<swarmwatch.run.id>", "span:<trace>/<span>",
// "msg:<message id>", "wf:<workflow run id>", "wfstage:<workflow>/<stage>".
type RunLink struct {
	RunID  string `json:"run_id"`
	TurnID string `json:"turn_id,omitempty"`
	Role   string `json:"role"`
	Key    string `json:"key"`
	// Time is when the key became ready (provides: output ready, gate
	// opened) or was claimed (needs: downstream turn claimed or started).
	// The difference is the hand-off wait of the resulting edge.
	Time time.Time `json:"time,omitzero"`
	// Meta qualifies the key, e.g. "gate" for a gate stage.
	Meta string `json:"meta,omitempty"`
}

// RunState is the per-run state the stall evaluator needs, derived during
// assembly.
type RunState struct {
	RunID string `json:"run_id"`
	// Filled in by the store from the runs table when read.
	RootID   string    `json:"root_id,omitempty"`
	ParentID string    `json:"parent_id,omitempty"`
	Status   RunStatus `json:"status,omitempty"`

	LastProgress  time.Time `json:"last_progress,omitzero"`
	OpenTurns     int       `json:"open_turns"`
	HostID        string    `json:"host_id,omitempty"`
	Endpoint      string    `json:"endpoint,omitempty"`
	WorkflowRunID string    `json:"workflow_run_id,omitempty"`
	StageID       string    `json:"stage_id,omitempty"`
	StageKind     string    `json:"stage_kind,omitempty"`   // agent | gate
	StageStatus   string    `json:"stage_status,omitempty"` // normalised, see rungraph.StageStatus
	GateID        string    `json:"gate_id,omitempty"`      // proposal id blocking the stage
}

// StallReason says why a run or turn is not progressing (DESIGN.md §5.2).
type StallReason string

// Stall reasons.
const (
	StallAwaitingGate     StallReason = "awaiting_gate"
	StallHostOffline      StallReason = "host_offline"
	StallQueuedOnEndpoint StallReason = "queued_on_endpoint"
	StallUnknown          StallReason = "unknown"
)

// Stall is one verdict of the stall evaluator: a run that is stalled, or a
// turn that was abandoned or timed out. Verdicts are recomputed on a ticker
// and replaced as a set.
type Stall struct {
	SubjectKind string      `json:"subject_kind"` // run | turn
	SubjectID   string      `json:"subject_id"`
	RunID       string      `json:"run_id"`
	RootID      string      `json:"root_id,omitempty"`
	State       string      `json:"state"` // RunStalled, RunAbandoned (runs); OutcomeAbandoned, OutcomeTimeout (turns)
	Reason      StallReason `json:"reason"`
	Since       time.Time   `json:"since"` // last progress
	Detail      string      `json:"detail,omitempty"`
	HostID      string      `json:"host_id,omitempty"`
	Endpoint    string      `json:"endpoint,omitempty"`
	GateID      string      `json:"gate_id,omitempty"`
	EvaluatedAt time.Time   `json:"evaluated_at"`
}

// HostLiveness is the last known liveness of a host, from heartbeat and
// shutdown events (swarmwatch.host.*).
type HostLiveness struct {
	HostID   string    `json:"host_id"`
	LastSeen time.Time `json:"last_seen"`
	// OfflineAt is set when the host announced it went down (or a crash was
	// detected) after LastSeen.
	OfflineAt time.Time `json:"offline_at,omitzero"`
	// Source is the per-source ingest token the liveness record came with
	// ("" for the shared token or none). A host first reported under a
	// source is bound to it: other tokens cannot keep it alive or mark it
	// offline.
	Source string `json:"source,omitempty"`
}
