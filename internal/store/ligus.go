package store

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Ligus exporter records (PLAN.md WS5, docs/spike/ligus-exporter.md). These
// are mutable entity rows derived from a Ligus event log:
// the immutable spans and events go through Store.WriteBatch like every
// other source, and these tables hold the state that changes after the
// fact (a turn that completes, a proposal that gets voted on, a workflow
// stage that moves on). They never hold message, proposal or prompt text.

// LigusTurn is one assistant or agent reply in a Ligus chat.
type LigusTurn struct {
	MessageID   string        `json:"message_id"`
	SpanID      string        `json:"span_id"` // the turn's invoke_agent span id; the turn id (swarmwatch.turn.id, run graph, cost ledger) is MessageID
	WorkspaceID string        `json:"workspace_id"`
	ChatID      string        `json:"chat_id"`
	AgentID     string        `json:"agent_id,omitempty"`   // responderId; empty = the chat's primary runtime
	AgentName   string        `json:"agent_name,omitempty"` // agent label derived from the pseudonymous id (ligus.AgentLabel); never a display name
	RuntimeID   string        `json:"runtime_id,omitempty"` // e.g. claude-code
	Role        string        `json:"role"`                 // assistant | agent
	MsgKind     string        `json:"msg_kind"`             // message | proposal | executionResult | handoffSummary
	TriggerID   string        `json:"trigger_id,omitempty"` // replyToMessageId
	HostID      string        `json:"host_id,omitempty"`    // device that claimed the trigger, else origin device
	RunID       string        `json:"run_id"`               // swarmwatch run the turn belongs to
	RetryOf     string        `json:"retry_of,omitempty"`   // removed reply to the same trigger
	CreatedAt   time.Time     `json:"created_at"`
	TriggeredAt time.Time     `json:"triggered_at,omitempty"`
	ClaimedAt   time.Time     `json:"claimed_at,omitempty"`
	FirstChunk  time.Time     `json:"first_chunk_at,omitempty"`
	CompletedAt time.Time     `json:"completed_at,omitempty"`
	Outcome     model.Outcome `json:"outcome,omitempty"` // empty while in flight
	BodyLen     int           `json:"body_len"`          // length only; the body is never read beyond len()
	ToolCalls   int           `json:"tool_calls"`
	Streaming   bool          `json:"streaming"`
	Removed     bool          `json:"removed,omitempty"`
}

// LigusProposal is a proposal's folded state.
type LigusProposal struct {
	ID               string    `json:"id"`
	WorkspaceID      string    `json:"workspace_id"`
	ChatID           string    `json:"chat_id"`
	Kind             string    `json:"kind"`   // fileDiff | command | decision
	Status           string    `json:"status"` // as Ligus's projection folds it
	Recount          string    `json:"recount_status"`
	ProducingAgentID string    `json:"producing_agent_id,omitempty"`
	RunID            string    `json:"run_id"`
	Required         int       `json:"required_approvals"`
	Approvals        int       `json:"approvals"`  // current up-votes (latest vote per actor)
	Rejections       int       `json:"rejections"` // current down-votes
	Revises          int       `json:"revises"`    // change requests (refinements with requestChanges)
	Comments         int       `json:"comments"`   // plain refinement notes
	Revision         int       `json:"revision"`   // 0 for an original, n for the nth revised version
	ParentID         string    `json:"parent_id,omitempty"`
	SupersededBy     string    `json:"superseded_by,omitempty"`
	Dismissed        bool      `json:"dismissed,omitempty"`
	DiffAdded        int       `json:"diff_lines_added"`
	DiffRemoved      int       `json:"diff_lines_removed"`
	ChangedFiles     int       `json:"changed_files"`
	CreatedAt        time.Time `json:"created_at"`
	DecidedAt        time.Time `json:"decided_at,omitempty"`
	AppliedAt        time.Time `json:"applied_at,omitempty"`
}

// LigusWorkflowRun is one workflow run.
type LigusWorkflowRun struct {
	ID           string    `json:"id"`
	WorkspaceID  string    `json:"workspace_id"`
	ChatID       string    `json:"chat_id"`
	DefinitionID string    `json:"definition_id"`
	Name         string    `json:"name"`
	Status       string    `json:"status"` // running | awaitingGate | completed | failed | halted | canceled
	RunID        string    `json:"run_id"`
	StartedAt    time.Time `json:"started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	EndedAt      time.Time `json:"ended_at,omitempty"`
}

// LigusStageRun is one node of a workflow run.
type LigusStageRun struct {
	WorkflowRunID string    `json:"workflow_run_id"`
	NodeID        string    `json:"node_id"`
	ChatID        string    `json:"chat_id"`
	Name          string    `json:"name"`
	Kind          string    `json:"kind"` // agent | gate
	AgentID       string    `json:"agent_id,omitempty"`
	Status        string    `json:"status"` // pending | running | awaitingApproval | succeeded | failed | rejected | skipped
	MessageID     string    `json:"message_id,omitempty"`
	ProposalID    string    `json:"proposal_id,omitempty"`
	Attempts      int       `json:"attempts"`
	RunID         string    `json:"run_id"`
	TurnRunID     string    `json:"turn_run_id,omitempty"` // run of the agent turn that did the stage's work
	StartedAt     time.Time `json:"started_at,omitempty"`
	StatusSince   time.Time `json:"status_since,omitempty"`
	EndedAt       time.Time `json:"ended_at,omitempty"`
}

// LigusHost is a registered workspace host. LastSeen is not liveness: live
// presence moved to relay presence slots that are not in the log.
type LigusHost struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Kind        string    `json:"kind"` // device | worker
	LastSeen    time.Time `json:"last_seen,omitempty"`
	Removed     bool      `json:"removed,omitempty"`
}

// LigusAgent is a workspace agent (persona) from the roster. Every id is a
// keyed pseudonym and Name is the derived label (ligus.AgentLabel), never
// the agent's display name (DESIGN.md §11).
type LigusAgent struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Name        string `json:"name"`
	RuntimeID   string `json:"runtime_id"`
	HostID      string `json:"host_id,omitempty"`
	Removed     bool   `json:"removed,omitempty"`
}

// LigusEdgeHint is an edge the exporter knows from the log (stage, gate,
// handoff, retry) or infers (turn ↔ runtime OTel). The run-graph's
// cross-session pass (PLAN.md WS2) turns hints into edges.
type LigusEdgeHint struct {
	model.Edge
	SessionID string `json:"session_id,omitempty"`
}

// LigusUpdate is everything one exporter step changed. Rows are upserts by
// primary key.
type LigusUpdate struct {
	Turns        []LigusTurn
	Proposals    []LigusProposal
	WorkflowRuns []LigusWorkflowRun
	StageRuns    []LigusStageRun
	Hosts        []LigusHost
	Agents       []LigusAgent
	Edges        []LigusEdgeHint
}

// Empty reports whether u changes nothing.
func (u LigusUpdate) Empty() bool {
	return len(u.Turns)+len(u.Proposals)+len(u.WorkflowRuns)+len(u.StageRuns)+len(u.Hosts)+len(u.Agents)+len(u.Edges) == 0
}

// LigusFilter selects Ligus rows. Zero fields match everything.
type LigusFilter struct {
	WorkspaceID string
	ChatID      string
	Since       time.Time // created/started at or after
	Limit       int       // 0 = no limit
}

// LigusStore persists the Ligus exporter's checkpoint and entity rows. It
// is a separate interface from Store so backends can add it independently;
// the SQLite store implements both.
type LigusStore interface {
	// LigusCheckpoint returns the persisted cursor (last Ligus events.row_id
	// processed) and exporter state for a source database; zero values when
	// the source has never been read.
	LigusCheckpoint(ctx context.Context, source string) (cursor int64, state []byte, err error)
	// ApplyLigus upserts u and advances the source's checkpoint, atomically.
	ApplyLigus(ctx context.Context, source string, cursor int64, state []byte, u LigusUpdate) error

	LigusTurns(ctx context.Context, f LigusFilter) ([]LigusTurn, error)
	LigusProposals(ctx context.Context, f LigusFilter) ([]LigusProposal, error)
	LigusWorkflowRuns(ctx context.Context, f LigusFilter) ([]LigusWorkflowRun, error)
	LigusStageRuns(ctx context.Context, workflowRunID string) ([]LigusStageRun, error)
	LigusHosts(ctx context.Context, workspaceID string) ([]LigusHost, error)
	LigusAgents(ctx context.Context, workspaceID string) ([]LigusAgent, error)
	LigusEdgeHints(ctx context.Context) ([]LigusEdgeHint, error)
}
