package ligus

// The swarmwatch.* vocabulary the run graph reads (DESIGN.md §5.4). These
// mirror internal/rungraph/attrs.go from the run-graph workstream (WS2) name
// for name; keep them identical when either side changes.
const (
	AttrTurnID          = "swarmwatch.turn.id" // the Ligus message id of the reply
	AttrTurnTriggerID   = "swarmwatch.turn.trigger_id"
	AttrTurnTriggerKind = "swarmwatch.turn.trigger_kind" // user | agent
	AttrTurnOutcome     = "swarmwatch.turn.outcome"
	AttrTurnOutputID    = "swarmwatch.turn.output_id" // the message the turn produced (provides msg:<id>)
	AttrTurnOutputLen   = "swarmwatch.turn.output_length"
	AttrTurnToolCalls   = "swarmwatch.turn.tool_calls"
	AttrTurnQueueMS     = "swarmwatch.turn.queue_ms"
	AttrTurnStartMS     = "swarmwatch.turn.start_ms"

	AttrWorkflowRunID  = "swarmwatch.workflow.run_id"
	AttrWorkflowStatus = "swarmwatch.workflow.status" // running | awaiting_gate | completed | failed | halted | canceled
	AttrStageID        = "swarmwatch.workflow.stage_id"
	AttrStageKind      = "swarmwatch.workflow.stage_kind"   // agent | gate
	AttrStageDependsOn = "swarmwatch.workflow.depends_on"   // comma-separated stage ids
	AttrStageStatus    = "swarmwatch.workflow.stage_status" // normalised, see stageStatus
	AttrProposalID     = "swarmwatch.proposal.id"
	AttrHostID         = "swarmwatch.host.id"

	EventTurnTriggered   = "swarmwatch.turn.triggered"
	EventTurnClaimed     = "swarmwatch.turn.claimed"
	EventTurnFirstOutput = "swarmwatch.turn.first_output"
	EventTurnCompleted   = "swarmwatch.turn.completed"
	EventTurnRemoved     = "swarmwatch.turn.removed"
	EventStageStatus     = "swarmwatch.workflow.stage"
	// EventWorkflowStatus reports a workflow run's status change (records
	// with a run id and no stage id belong to the workflow run itself).
	EventWorkflowStatus = "swarmwatch.workflow.run"
)

// stageStatus normalises Ligus's camelCase node status (awaitingApproval →
// awaiting_approval); the others are already in the shared set.
func stageStatus(s string) string {
	if s == "awaitingApproval" {
		return "awaiting_approval"
	}
	return s
}

// workflowStatus normalises Ligus's run status (awaitingGate → awaiting_gate).
func workflowStatus(s string) string {
	if s == "awaitingGate" {
		return "awaiting_gate"
	}
	return s
}
