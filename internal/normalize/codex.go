package normalize

import (
	"regexp"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// codexMapper maps OpenAI Codex CLI telemetry (service.name codex_exec,
// codex_cli_rs, codex-*), configured with an [otel] block (swarmwatch env
// codex).
//
// Observed with 0.145.0 (testdata/otlp/codex-0.145.0-*.jsonl):
//   - logs carry the event name in the event.name attribute (the OTLP
//     event name is "event <source file:line>") and the session in
//     conversation.id;
//   - one model call is one codex.sse_event with event.kind=
//     response.completed and OpenAI-style counts (input_token_count
//     includes cached_token_count and cache_write_token_count); a failed
//     call is a codex.sse_event with error.message holding the API error
//     envelope;
//   - spans are the CLI's internal tracing spans (~70 per turn). Only
//     session_task.turn (one turn; turn.id, model, aggregated
//     codex.turn.token_usage.*) and try_run_sampling_request (one model
//     call attempt) are interpreted; the conversation id appears on only a
//     few spans (thread_id, or thread.id on session_task.*), so the rest
//     inherit it from their trace.
type codexMapper struct{}

var uuidLike = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (codexMapper) span(sp *model.Span, a attrs) {
	switch sp.Name {
	case "session_task.turn":
		sp.Kind = model.KindInvokeAgent
	case "try_run_sampling_request":
		sp.Kind = model.KindChat
	default:
		sp.Kind = kindFromOperation(a["gen_ai.operation.name"])
	}
	sp.SessionID = a.first("conversation.id", "thread_id")
	if sp.SessionID == "" && uuidLike.MatchString(a["thread.id"]) {
		sp.SessionID = a["thread.id"]
	}
	sp.Model = a.first("model", "gen_ai.response.model", "gen_ai.request.model")
	sp.ToolName = a.first("tool_name", "gen_ai.tool.name")
	// Turn spans repeat their calls' usage as codex.turn.token_usage.*;
	// usage is counted from the per-call sse events only.
	sp.Outcome = genaiOutcome(a)
}

func codexUsage(a attrs) (model.Usage, bool) {
	in, ok1 := a.int("input_token_count")
	out, ok2 := a.int("output_token_count")
	if !ok1 && !ok2 {
		return model.Usage{}, false
	}
	cr, _ := a.int("cached_token_count")
	cw, _ := a.int("cache_write_token_count")
	rs, _ := a.int("reasoning_token_count")
	unc := in - cr - cw
	if unc < 0 {
		unc = 0
	}
	return model.Usage{InputTokens: unc, OutputTokens: out, CacheReadTokens: cr, CacheWriteTokens: cw, ReasoningTokens: rs, Reported: true}, true
}

func (codexMapper) event(ev *model.Event, a attrs) {
	if n := a["event.name"]; n != "" {
		ev.Name = n
	}
	ev.SessionID = a.first("conversation.id", "session.id")
	ev.Model = a.first("model", "slug")
	switch ev.Name {
	case "codex.sse_event":
		if msg := a["error.message"]; msg != "" {
			ev.Outcome = model.OutcomeError
			setErrorType(a, apiErrorCode(msg), a["http.response.status_code"], "api_error")
			return
		}
		if a["event.kind"] == "response.completed" {
			if u, ok := codexUsage(a); ok {
				ev.Usage = u
				ev.Outcome = model.OutcomeSuccess
			}
		}
	case "codex.api_request", "codex.websocket_request", "codex.websocket_connect", "codex.tool_result":
		ev.Outcome = model.OutcomeSuccess
		if isFalse(a["success"]) {
			ev.Outcome = model.OutcomeError
			setErrorType(a, a["http.response.status_code"], a["status_code"], "request_error")
		}
	}
}

// keepLog drops streaming deltas: against an SSE provider (a local
// OpenAI-compatible server's /v1/responses) Codex logs one codex.sse_event
// per delta (response.output_text.delta, response.reasoning_text.delta,
// ...), hundreds per turn, each with the full resource attribute set.
// Usage and outcome come from response.completed and from error events,
// and TTFT is not derived from deltas, so they are dropped; the other
// stream events (response.created, output_item.done, completed) are kept
// and still mark progress for the stall evaluator.
func (codexMapper) keepLog(ev *model.Event, a attrs) bool {
	if ev.Name != "codex.sse_event" || ev.Outcome != "" || a["error.message"] != "" {
		return true
	}
	return !strings.HasSuffix(a["event.kind"], ".delta")
}
