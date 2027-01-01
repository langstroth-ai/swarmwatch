package rungraph

import "github.com/langstroth-ai/swarmwatch/internal/model"

// The swarmwatch.* attributes and event names the run graph reads
// (DESIGN.md §5.4). Any source can stamp them: the Ligus exporter (WS5),
// `swarmwatch wrap`, a custom SDK. Runtime-native signals (Claude Code,
// Copilot CLI) are read directly and need none of these.
//
// # Turns
//
// A turn is identified by AttrTurnID when the source has one; otherwise by
// its invoke_agent span, its prompt.id (Claude Code without traces) or, for a
// subagent run with no turn span, the run itself. Lifecycle events with the
// same AttrTurnID merge into one turn, so a source can report a turn that is
// still running (an open turn) and complete it later:
//
//	EventTurnTriggered   the trigger arrived (queue starts)          trigger id/kind
//	EventTurnClaimed     a host claimed it (queue ends, work starts)  host id
//	EventTurnFirstOutput first output chunk                           -
//	EventTurnCompleted   finished                                     outcome, output length, tool calls, error.type
//	EventTurnRemoved     the reply was removed (a later turn on the same trigger is a retry)
//
// Every lifecycle event also counts as progress for stall detection.
//
// # Cross-run links
//
// Runs reference each other across sessions by key (see links.go):
//
//	AttrRunID / AttrRunParentID   wrap: the wrapped process's run and its launcher's run
//	AttrTurnOutputID              the message a turn produced (provides msg:<id>)
//	AttrTurnTriggerID + kind=agent the message a turn answers (needs msg:<id>; a hand-off)
//	AttrWorkflowRunID, AttrStageID, AttrStageKind, AttrStageDependsOn, AttrStageStatus, AttrProposalID
//	                              workflow stages (stage and gate edges, awaiting-gate stalls)
//
// # Process exits
//
// EventRunExited (exit.go), sent by wrap with AttrRunID, closes the open
// work of the run that carries the same run id.
//
// # Hosts
//
// EventHostHeartbeat / EventHostOffline with AttrHostID drive host liveness
// (abandoned turns, host-offline stalls).
const (
	AttrRunID       = "swarmwatch.run.id"
	AttrRunParentID = "swarmwatch.run.parent_id"

	AttrTurnID          = "swarmwatch.turn.id"
	AttrTurnTriggerID   = "swarmwatch.turn.trigger_id"
	AttrTurnTriggerKind = "swarmwatch.turn.trigger_kind"
	AttrTurnOutcome     = "swarmwatch.turn.outcome"
	AttrTurnOutputID    = "swarmwatch.turn.output_id"
	AttrTurnOutputLen   = "swarmwatch.turn.output_length"
	AttrTurnToolCalls   = "swarmwatch.turn.tool_calls"
	AttrTurnQueueMS     = "swarmwatch.turn.queue_ms"
	AttrTurnStartMS     = "swarmwatch.turn.start_ms"

	AttrWorkflowRunID  = "swarmwatch.workflow.run_id"
	AttrWorkflowStatus = "swarmwatch.workflow.status" // running | awaiting_gate | completed | failed | halted | canceled
	AttrStageID        = "swarmwatch.workflow.stage_id"
	AttrStageKind      = "swarmwatch.workflow.stage_kind" // agent | gate
	AttrStageDependsOn = "swarmwatch.workflow.depends_on" // comma-separated stage ids
	AttrStageStatus    = "swarmwatch.workflow.stage_status"
	AttrProposalID     = "swarmwatch.proposal.id"

	AttrHostID        = "swarmwatch.host.id"
	AttrEndpoint      = "swarmwatch.inference.endpoint"
	AttrBlockedOnUser = "swarmwatch.tool.blocked_on_user_ms"
	AttrErrorType     = "error.type"
	AttrServerAddress = "server.address"
	AttrServerPort    = "server.port"
	attrOTelHostID    = "host.id"
	// AttrHostName is the OTel resource host.name: the machine a record
	// came from, shown as the run's and turn's host.
	AttrHostName = "host.name"
	// AttrHostChosen is the machine name the sender chose (swarmwatch env
	// and wrap set it; = hostattr.AttrChosen). It beats host.name, which
	// SDKs fill with the OS hostname.
	AttrHostChosen = "swarmwatch.host.name"
	// AttrHostSource is how the receiver decided the name: sender, token
	// or alias (= hostattr.AttrSource).
	AttrHostSource     = "swarmwatch.host.source"
	attrPromptID       = "prompt.id"
	attrCopilotInitiat = "github.copilot.initiator"
)

// HostOf is the machine a record names, for display: the sender's chosen
// name, else host.name, else the host id. Empty when the record names
// none.
func HostOf(at map[string]string) string {
	return firstNonEmpty(at[AttrHostChosen], at[AttrHostName], at[AttrHostID], at[attrOTelHostID])
}

// HostSourceOf is how HostOf's name was decided (model.HostSource*): the
// receiver's label, else "sender" when the record names a machine.
func HostSourceOf(at map[string]string) string {
	if HostOf(at) == "" {
		return ""
	}
	switch s := at[AttrHostSource]; s {
	case model.HostSourceSender, model.HostSourceToken, model.HostSourceAlias:
		return s
	}
	return model.HostSourceSender
}

// Lifecycle and liveness event names.
const (
	EventTurnTriggered   = "swarmwatch.turn.triggered"
	EventTurnClaimed     = "swarmwatch.turn.claimed"
	EventTurnFirstOutput = "swarmwatch.turn.first_output"
	EventTurnCompleted   = "swarmwatch.turn.completed"
	EventTurnRemoved     = "swarmwatch.turn.removed"
	EventStageStatus     = "swarmwatch.workflow.stage"

	EventHostHeartbeat = "swarmwatch.host.heartbeat"
	EventHostOffline   = "swarmwatch.host.offline"
)

// Normalised workflow stage statuses (AttrStageStatus). Sources map their
// own vocabulary onto these; NormStageStatus accepts Ligus's camelCase too.
const (
	StagePending          = "pending"
	StageRunning          = "running"
	StageAwaitingApproval = "awaiting_approval"
	StageSucceeded        = "succeeded"
	StageFailed           = "failed"
	StageRejected         = "rejected"
	StageSkipped          = "skipped"
)

// NormStageStatus maps a stage status onto the normalised set.
func NormStageStatus(s string) string {
	switch s {
	case "awaitingApproval", "awaitingGate", "awaiting_gate", "awaiting-approval":
		return StageAwaitingApproval
	case "completed", "success", "done":
		return StageSucceeded
	case "error":
		return StageFailed
	}
	return s
}

// workflowDone reports whether a workflow run status is terminal, and
// whether it failed.
func workflowDone(s string) (done, failed bool) {
	switch s {
	case "completed", "succeeded", "success":
		return true, false
	case "failed", "halted", "canceled", "cancelled", "rejected":
		return true, true
	}
	return false, false
}

// stageDone reports whether a stage status is terminal.
func stageDone(s string) bool {
	switch s {
	case StageSucceeded, StageFailed, StageRejected, StageSkipped:
		return true
	}
	return false
}
