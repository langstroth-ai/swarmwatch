package normalize

import "github.com/langstroth-ai/swarmwatch/internal/model"

// copilotMapper maps GitHub Copilot CLI telemetry (service.name=github-copilot).
//
// Observed with 1.0.106 (testdata/otlp/copilot-cli-*.jsonl): plain GenAI
// spans invoke_agent -> chat / execute_tool, subagents as execute_tool(task)
// -> invoke_agent <name>. invoke_agent spans repeat their chats' usage and
// nano_aiu as aggregates; only chat spans are counted (genaiMapper already
// reads usage on chat spans only). Copilot emits no logs: its signals are
// span events, of which copilotSpanEvents become model events.
//
// Failures: a failed call is a span with status ERROR (and error.type when
// Copilot sets it); a content_filter finish reason is a refusal.
type copilotMapper struct{ genaiMapper }

// copilotSpanEvents are the Copilot span events kept as model events.
// session.shutdown carries total_premium_requests (seen in interactive
// sessions; prompt mode exits without it); usage_info carries context
// pressure; system.notification carries agent_idle (subagent done).
var copilotSpanEvents = map[string]bool{
	"github.copilot.session.shutdown":    true,
	"github.copilot.session.usage_info":  true,
	"github.copilot.system.notification": true,
	"github.copilot.user.message":        true,
}

func (copilotMapper) spanEvent(ev *model.Event, sp *model.Span, a attrs) bool {
	if !copilotSpanEvents[ev.Name] {
		return false
	}
	ev.SessionID = sp.SessionID
	if ev.Name == "github.copilot.session.shutdown" && a["github.copilot.shutdown_type"] == "error" {
		ev.Outcome = model.OutcomeError
		setErrorType(a, "session_error")
	}
	return true
}

func (m copilotMapper) span(sp *model.Span, a attrs) {
	m.genaiMapper.span(sp, a)
	// Copilot sets gen_ai.conversation.id to the CLI session id.
	sp.SessionID = a.first("gen_ai.conversation.id", "session.id")
}

func (m copilotMapper) event(ev *model.Event, a attrs) { m.genaiMapper.event(ev, a) }
