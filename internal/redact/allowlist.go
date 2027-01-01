package redact

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// The store keeps only attributes it has a use for. Every span and event
// attribute and every metric label that reaches the store must be named
// here (or match one of the shape rules below) and its value must have the
// expected shape; everything else is dropped, whatever its key. A runtime
// that starts sending a new free-text attribute is therefore dropped by
// default, before anyone notices it exists.
//
// The lists are derived from what the run graph, cost ledger, colony
// views, API and UI read (TestCodeVocabularyAllowed checks every Attr*
// constant in the code against them) and the low-cardinality metadata of
// the runtime fixtures under testdata/otlp. To keep a new attribute, add
// it here with the narrowest class that fits its values.

// class is the shape an allowed attribute value must have.
type class uint8

const (
	// cTok: a name or identifier: at most maxTok bytes, no control
	// characters, at most maxSpaces spaces (agent, tool, model, host
	// names, ids, enums).
	cTok class = iota + 1
	// cCode: a short machine code: at most maxCode bytes, no spaces
	// (error classes, statuses, reasons).
	cCode
	// cNum: a finite number.
	cNum
	// cBool: true or false.
	cBool
	// cList: a comma-separated or JSON-array list of cTok items without
	// spaces, at most maxList bytes in all.
	cList
	// cDecision: a tool permission decision, from a fixed set.
	cDecision
)

const (
	maxTok    = 128
	maxCode   = 64
	maxList   = 512
	maxSpaces = 3
)

// attrAllow lists the span and event attributes the store keeps.
// Identity attributes (hashed), keyed workspace keys (re-keyed) and the
// derived billing account id are kept as well; see Policy.attrs.
var attrAllow = map[string]class{
	// OpenTelemetry resource and service metadata.
	"service.name": cTok, "service.version": cTok, "service.instance.id": cTok,
	"telemetry.sdk.name": cTok, "telemetry.sdk.language": cTok, "telemetry.sdk.version": cTok,
	"os.type": cCode, "os.version": cTok, "host.arch": cCode, "host.name": cTok,
	"terminal.type": cTok, "process.exit.code": cNum, "process.executable.name": cTok,
	"cloud.provider": cCode, "cloud.platform": cCode, "cloud.region": cCode,

	// GenAI semantic conventions.
	"gen_ai.system": cTok, "gen_ai.provider.name": cTok, "gen_ai.operation.name": cTok,
	"gen_ai.request.model": cTok, "gen_ai.response.model": cTok, "gen_ai.response.id": cTok,
	"gen_ai.response.finish_reasons": cList, "gen_ai.request.stream": cBool,
	"gen_ai.conversation.id": cTok, "gen_ai.agent.id": cTok, "gen_ai.agent.name": cTok,
	"gen_ai.tool.name": cTok, "gen_ai.tool.type": cCode, "gen_ai.tool.call.id": cTok,
	"gen_ai.token.type": cCode, "gen_ai.transfer.target.name": cTok,
	"gen_ai.response.time_to_first_chunk": cNum, "gen_ai.server.time_to_first_token": cNum,
	"gen_ai.server.request.duration": cNum,
	"error.type":                     cCode, "server.address": cTok, "server.port": cNum,
	"http.response.status_code": cNum, "http.request.method": cCode, "http.method": cCode,
	"rpc.system": cCode, "rpc.method": cTok, "mcp.server.name": cTok, "mcp_server_name": cTok,

	// Claude Code.
	"session.id": cTok, "prompt.id": cTok, "request_id": cTok, "client_request_id": cTok,
	"message.uuid": cTok, "tool_use_id": cTok, "agent_id": cTok, "parent_agent_id": cTok,
	"agent.name": cTok, "agent_type": cTok, "agent.source": cCode, "tool_name": cTok,
	"tool_source": cCode, "span.type": cCode, "model": cTok, "final_model": cTok,
	"decision": cDecision, "source": cCode, "status_code": cCode, "error_class": cCode,
	"stop_reason": cCode, "success": cBool, "speed": cCode, "effort": cCode,
	"query_source": cCode, "query_source_safe": cCode, "permission_mode": cCode,
	"event.name": cTok, "event.sequence": cNum, "event.timestamp": cTok,
	"bash_command_class": cCode, "interaction.sequence": cNum, "parent.source": cCode,
	"tool_name_safe": cTok, "transport_type": cCode, "server_scope": cCode,

	// Codex.
	"conversation.id": cTok, "thread.id": cTok, "thread_id": cTok, "turn.id": cTok, "turn_id": cTok,
	"submission.id": cTok, "call_id": cTok, "event.kind": cCode, "slug": cTok,
	"provider": cCode, "provider_name": cCode, "originator": cTok, "auth_mode": cCode,
	"reasoning_effort": cCode, "model_reasoning_effort": cCode, "codex.op": cCode,
	"app.version": cTok, "wire_api": cCode, "transport": cCode, "api.path": cCode,
	"startup.phase": cTok, "startup.status": cCode,

	// Gemini CLI.
	"installation.id": cTok, "prompt_id": cTok, "function_name": cTok, "error_type": cCode,
	"auth_type": cCode, "approval_mode": cCode, "finish_reasons": cList,

	// Copilot CLI.
	"github.copilot.initiator": cCode, "github.copilot.interaction_id": cTok,
	"github.copilot.service_request_id": cTok, "github.copilot.turn_id": cTok,
	"github.copilot.agent.type": cCode, "github.copilot.cost": cNum, "github.copilot.nano_aiu": cNum,
	"github.copilot.shutdown_type": cCode, "github.copilot.user.message.interaction_id": cTok,
	"github.copilot.user.message.turn_id": cTok, "github.copilot.user.message.source": cCode,
	"github.copilot.system.notification.type":       cCode,
	"github.copilot.system.notification.agent_id":   cTok,
	"github.copilot.system.notification.agent_type": cCode,

	// Inference gateways (api/ui_calls.go also reads route, outcome,
	// retries and matched_blocks under any namespace: gatewayLeaves).
	"swarmwatch.inference.endpoint": cTok,

	// Ligus exporter vocabulary that is not under swarmwatch.*.
	"ligus.workspace_id": cTok, "ligus.runtime_id": cTok, "ligus.message_kind": cCode,
	"ligus.chat_id": cTok, "ligus.coordinator.inferred": cBool, "ligus.flow.reference": cTok,
	"ligus.route.until_ms": cNum, "ligus.workflow.lease_epoch": cNum,
	"ligus.turn.tests_passed": cBool, "ligus.turn.error_kind": cCode, "ligus.experiment.upstream_arm": cTok,
	"ligus.route.reason": cCode, "ligus.route.failures": cNum, "ligus.route.route": cTok,
	"ligus.workflow.definition_id": cTok, "ligus.coordinator.current_epoch": cNum,
	"ligus.coordinator.claim_reason": cCode, "ligus.flow.edge": cCode, "ligus.flow.wait_ms": cNum,
	"ligus.throttle.deferred": cBool, "ligus.throttle.priority": cTok, "ligus.throttle.threshold_pct": cNum,
	"ligus.throttle.utilization_pct": cNum, "ligus.tools.dropped_policy": cNum,

	// swarmwatch's own vocabulary (rungraph/attrs.go, colony, claims,
	// calibration, hostattr, wrap).
	"swarmwatch.run.id": cTok, "swarmwatch.run.parent_id": cTok, "swarmwatch.run.exit_signal": cCode,
	"swarmwatch.run.duration_ms": cNum, "swarmwatch.runtime.name": cTok, "swarmwatch.wrap.runtime_name": cTok,
	"swarmwatch.turn.id": cTok, "swarmwatch.turn.trigger_id": cTok, "swarmwatch.turn.trigger_kind": cCode,
	"swarmwatch.turn.outcome": cCode, "swarmwatch.turn.output_id": cTok, "swarmwatch.turn.output_length": cNum,
	"swarmwatch.turn.tool_calls": cNum, "swarmwatch.turn.queue_ms": cNum, "swarmwatch.turn.start_ms": cNum,
	"swarmwatch.turn.duration_ms": cNum,
	"swarmwatch.workflow.run_id":  cTok, "swarmwatch.workflow.status": cCode, "swarmwatch.workflow.stage_id": cTok,
	"swarmwatch.workflow.stage_kind": cCode, "swarmwatch.workflow.depends_on": cList,
	"swarmwatch.workflow.stage_status": cCode, "swarmwatch.workflow.attempts": cNum,
	"swarmwatch.host.id": cTok, "swarmwatch.host.name": cTok, "swarmwatch.host.source": cCode,
	"swarmwatch.ingest.source":           cTok, // the per-source ingest token's name (stamped by the receiver)
	"swarmwatch.tool.blocked_on_user_ms": cNum, "swarmwatch.tool.server": cTok,
	"swarmwatch.tools.offered": cNum, "swarmwatch.tools.dropped_cap": cNum, "swarmwatch.tools.dropped_collision": cNum,
	"swarmwatch.proposal.id": cTok, "swarmwatch.proposal.status": cCode, "swarmwatch.proposal.kind": cCode,
	"swarmwatch.proposal.set_id": cTok, "swarmwatch.proposal.voter_agent": cTok, "swarmwatch.proposal.vote": cBool,
	"swarmwatch.proposal.time_to_decision_ms": cNum, "swarmwatch.proposal.required_approvals": cNum,
	"swarmwatch.proposal.revise_count": cNum, "swarmwatch.proposal.reverted": cBool,
	"swarmwatch.proposal_set.winner": cTok, "swarmwatch.proposal_set.quorum_k": cNum,
	"swarmwatch.proposal_set.stopped_by": cTok,
	"swarmwatch.ci.subject":              cTok, "swarmwatch.ci.status": cCode, "swarmwatch.vcs.commit": cTok,
	"swarmwatch.coordinator.scope": cCode, "swarmwatch.coordinator.scope_id": cTok,
	"swarmwatch.coordinator.holder": cTok, "swarmwatch.coordinator.lease_ms": cNum,
	"swarmwatch.coordinator.epoch": cNum, "swarmwatch.coordinator.beat": cTok,
	"swarmwatch.coordinator.member": cTok,
	"swarmwatch.task.class":         cTok, "swarmwatch.experiment.arm": cTok, "swarmwatch.handoff.parcel": cBool,
	"swarmwatch.agent.role": cCode, "swarmwatch.agent.id": cTok,
	"swarmwatch.route.task_class": cTok, "swarmwatch.route.chosen": cTok, "swarmwatch.route.preferred": cTok,
	"swarmwatch.route.explore": cBool, "swarmwatch.route.mode": cCode, "swarmwatch.route.shadow_choice": cTok,
	"swarmwatch.touch.kind": cCode,
	"swarmwatch.guard.gate": cCode, "swarmwatch.guard.verdict": cCode, "swarmwatch.guard.source": cTok,
	"swarmwatch.guard.subject": cCode, "swarmwatch.guard.reason": cCode,
	"swarmwatch.hygiene.kind": cCode, "swarmwatch.hygiene.count": cNum,
	"swarmwatch.worktree.state": cCode, "swarmwatch.workspace.id": cTok,
	"swarmwatch.progress.units": cNum, "swarmwatch.progress.kind": cCode,
	"swarmwatch.self_report.confidence": cNum, "swarmwatch.self_report.estimate_s": cNum,
	"swarmwatch.self_report.task_type": cTok, "swarmwatch.self_report.model": cTok,
	"swarmwatch.self_report.origin": cCode,
	"swarmwatch.claim.id":           cTok, "swarmwatch.claim.kind": cCode, "swarmwatch.claim.targets": cList,
}

// labelAllow lists the metric labels kept on OTLP metric points. Metric
// labels roll up into hourly series that are kept for good, so this list
// is shorter than attrAllow: low-cardinality dimensions only.
var labelAllow = map[string]class{
	"service.name": cTok, "service.version": cTok, "os.type": cCode, "host.arch": cCode,
	"host.name": cTok, "host": cTok, "endpoint": cTok, "terminal.type": cTok,
	"swarmwatch.host.name": cTok, "swarmwatch.host.source": cCode, "swarmwatch.host.id": cTok,
	"model": cTok, "type": cCode, "token_type": cCode, "provider": cCode, "plan": cTok,
	"status": cCode, "outcome": cCode, "success": cBool, "decision": cDecision, "effort": cCode,
	"tool": cTok, "tool_name": cTok, "agent.name": cTok, "start_type": cCode, "query_source": cCode,
	"session.id": cTok, "gen_ai.system": cTok, "gen_ai.provider.name": cTok, "gen_ai.operation.name": cTok,
	"gen_ai.request.model": cTok, "gen_ai.response.model": cTok, "gen_ai.token.type": cCode,
	"gen_ai.token.modality": cCode, "gen_ai.agent.name": cTok, "gen_ai.tool.name": cTok, "gen_ai.tool.type": cCode,
	"error.type": cCode, "server.address": cTok, "server.port": cNum,
	"github.copilot.sandbox.control": cCode, "github.copilot.sandbox.decision_kind": cCode,
	"github.copilot.sandbox.enforcement_point": cCode, "github.copilot.sandbox.outcome": cCode,
	"github.copilot.sandbox.platform": cCode,
	"app.version":                     cTok, "originator": cTok, "auth_mode": cCode, "sandbox_policy": cCode,
	"gpu": cTok, "device": cTok,
}

// gatewayLeaves are read by the inference-calls view under any
// non-standard namespace (rdnagw.route, gateway.retries).
var gatewayLeaves = map[string]class{
	"route": cCode, "outcome": cCode, "retries": cNum, "matched_blocks": cNum,
}

// numericSuffixes name counters and durations under any key. Their values
// must be numbers, which carry no text.
var numericSuffixes = []string{
	"_tokens", "_token_count", "tokens", "_count", "_ms", "_ns", "_bytes", "_length",
	"_usd", "_usd_micros", "_micros", "_pct", "_seconds",
}

// decisions are the tool permission decisions runtimes report.
var decisions = map[string]bool{
	"accept": true, "reject": true, "approved": true, "denied": true, "approve": true, "deny": true,
	"allow": true, "allowed": true, "block": true, "blocked": true, "abort": true, "aborted": true,
	"ask": true, "auto_accept": true, "modify": true, "cancel": true, "timeout": true,
	"approved_for_session": true, "user_abort": true, "config": true,
}

func numericKey(k string) bool {
	l := leaf(k)
	for _, s := range numericSuffixes {
		if strings.HasSuffix(l, s) {
			return true
		}
	}
	return false
}

// allowedClass returns the class of an allowed attribute (labels: a
// metric label) key, or 0.
func allowedClass(k string, labels bool) class {
	list := attrAllow
	if labels {
		list = labelAllow
	}
	if c, ok := list[k]; ok {
		return c
	}
	if labels {
		return 0
	}
	if c, ok := gatewayLeaves[leaf(k)]; ok && strings.Contains(k, ".") {
		return c
	}
	if numericKey(k) {
		return cNum
	}
	return 0
}

// tokenShaped reports whether v is a short name or identifier: no control
// characters, valid UTF-8, at most max bytes and spaces spaces.
func tokenShaped(v string, max, spaces int) bool {
	if len(v) > max || !utf8.ValidString(v) {
		return false
	}
	n := 0
	for _, r := range v {
		if r == ' ' {
			n++
			if n > spaces {
				return false
			}
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func listShaped(v string) bool {
	if len(v) > maxList {
		return false
	}
	t := strings.TrimSpace(v)
	var items []string
	if strings.HasPrefix(t, "[") {
		var xs []any
		if json.Unmarshal([]byte(t), &xs) != nil {
			return false
		}
		for _, x := range xs {
			s, ok := x.(string)
			if !ok {
				return false
			}
			items = append(items, s)
		}
	} else {
		items = strings.Split(t, ",")
	}
	for _, it := range items {
		if !tokenShaped(strings.TrimSpace(it), maxTok, 0) {
			return false
		}
	}
	return true
}

// valid reports whether v has the shape of class c.
func (c class) valid(v string) bool {
	switch c {
	case cTok:
		return tokenShaped(v, maxTok, maxSpaces)
	case cCode:
		return tokenShaped(v, maxCode, 0)
	case cNum:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case cBool:
		switch strings.ToLower(v) {
		case "true", "false", "1", "0":
			return true
		}
		return false
	case cList:
		return listShaped(v)
	case cDecision:
		return decisions[strings.ToLower(v)]
	}
	return false
}

// keepAllowed drops every key of a that is not allowed or whose value does
// not have its class's shape. kept reports keys that are kept whatever
// their name (identity hashes, keyed keys, the billing account id).
func keepAllowed(a map[string]string, labels bool, kept func(k string) bool) {
	for k, v := range a {
		if kept(k) {
			continue
		}
		if c := allowedClass(k, labels); c == 0 || !c.valid(v) {
			delete(a, k)
		}
	}
}

// AllowedAttr reports whether the store keeps attribute k with value v
// (tests and the existing-data scrub use it).
func AllowedAttr(k, v string) bool {
	c := allowedClass(k, false)
	return c != 0 && c.valid(v)
}

// AllowedAttrKey reports whether attribute key k is on the allowlist (with
// some value shape).
func AllowedAttrKey(k string) bool {
	return allowedClass(k, false) != 0 || identityKey(k) || keyedKeys[strings.ToLower(k)] || k == model.BillingAccountAttr
}
