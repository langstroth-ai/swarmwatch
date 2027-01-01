package normalize

import (
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// claudeMapper maps Claude Code telemetry (service.name=claude-code).
//
// Observed with 2.1.312 (testdata/otlp/claude-code-*.jsonl):
//   - spans carry span.type: interaction | llm_request | tool |
//     tool.execution | tool.blocked_on_user. Only interaction and tool set
//     gen_ai.operation.name; llm_request does not.
//   - token attributes are Anthropic-style: input_tokens is the uncached
//     remainder; cache_read_tokens / cache_creation_tokens are separate.
//   - subagent spans and events carry agent_id; parent_agent_id appears only
//     for nested subagents (absent for subagents of the main agent).
//   - api_request events carry the same request_id as the llm_request span
//     plus the runtime's list-price cost_usd.
type claudeMapper struct{}

func claudeUsage(a attrs) (model.Usage, bool) {
	in, ok1 := a.int("input_tokens")
	out, ok2 := a.int("output_tokens")
	if !ok1 && !ok2 {
		return model.Usage{}, false
	}
	cr, _ := a.int("cache_read_tokens")
	cw, _ := a.int("cache_creation_tokens")
	cost, _ := a.float("cost_usd")
	return model.Usage{InputTokens: in, OutputTokens: out, CacheReadTokens: cr, CacheWriteTokens: cw, CostUSD: cost, Reported: true}, true
}

// agentNameFromQuerySource turns "agent.builtin.general-purpose" or
// "agent:builtin:general-purpose" into "general-purpose".
func agentNameFromQuerySource(qs string) string {
	if !strings.HasPrefix(qs, "agent") {
		return ""
	}
	if i := strings.LastIndexAny(qs, ".:"); i >= 0 {
		return qs[i+1:]
	}
	return ""
}

func (claudeMapper) span(sp *model.Span, a attrs) {
	switch a["span.type"] {
	case "interaction":
		sp.Kind = model.KindInvokeAgent
	case "llm_request":
		sp.Kind = model.KindChat
	case "tool":
		sp.Kind = model.KindExecuteTool
	default:
		// tool.execution, tool.blocked_on_user and anything new: phases of
		// a tool call, kept but not interpreted on their own.
		sp.Kind = kindFromOperation(a["gen_ai.operation.name"])
	}
	sp.SessionID = a.first("session.id", "gen_ai.conversation.id")
	sp.AgentID = a.first("agent_id")
	sp.ParentAgent = a.first("parent_agent_id")
	sp.AgentName = a.first("agent.name")
	if sp.AgentName == "" {
		sp.AgentName = agentNameFromQuerySource(a["query_source_safe"])
	}
	sp.Model = a.first("gen_ai.response.model", "model", "gen_ai.request.model")
	sp.ToolName = a.first("tool_name", "gen_ai.tool.name")
	switch sp.Kind {
	case model.KindChat:
		sp.Usage, _ = claudeUsage(a)
		switch {
		case refused(finishReasons(a, "stop_reason", "gen_ai.response.finish_reasons")):
			sp.Outcome = model.OutcomeRefused
		case isFalse(a["success"]) || sp.StatusError:
			// Observed on 2.1.312 with a bad API key: span status ERROR,
			// success=false, status_code=401, error_class=invalid_api_key.
			sp.Outcome = model.OutcomeError
			setErrorType(a, a["error_class"], a["status_code"])
		}
	case model.KindExecuteTool, model.KindOther:
		if isFalse(a["success"]) {
			sp.Outcome = model.OutcomeError
			setErrorType(a, a["error_class"], "tool_error")
		}
	}
}

// claudeEventOutcome classifies Claude Code events. api_error and
// api_retries_exhausted carry status_code and a free-text error (dropped by
// redaction); api_refusal carries an optional category.
func claudeEventOutcome(ev *model.Event, a attrs) {
	switch ev.Name {
	case "claude_code.api_request":
		ev.Outcome = model.OutcomeSuccess
		if refused(finishReasons(a, "stop_reason")) {
			ev.Outcome = model.OutcomeRefused
		}
	case "claude_code.api_error", "claude_code.api_retries_exhausted":
		ev.Outcome = model.OutcomeError
		setErrorType(a, a["error_class"], a["status_code"], "api_error")
	case "claude_code.api_refusal":
		ev.Outcome = model.OutcomeRefused
		setErrorType(a, "refusal")
	case "claude_code.tool_result":
		ev.Outcome = model.OutcomeSuccess
		if isFalse(a["success"]) {
			ev.Outcome = model.OutcomeError
			setErrorType(a, "tool_error")
		}
	}
}

func (claudeMapper) event(ev *model.Event, a attrs) {
	if ev.Name == "" && a["event.name"] != "" {
		ev.Name = "claude_code." + a["event.name"]
	}
	ev.SessionID = a.first("session.id")
	ev.AgentID = a.first("agent_id")
	ev.ParentAgent = a.first("parent_agent_id")
	ev.Model = a.first("model")
	if ev.Name == "claude_code.api_request" {
		ev.Usage, _ = claudeUsage(a)
	}
	claudeEventOutcome(ev, a)
}
