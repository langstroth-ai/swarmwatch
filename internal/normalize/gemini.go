package normalize

import "github.com/langstroth-ai/swarmwatch/internal/model"

// geminiMapper maps Google Gemini CLI telemetry (service.name gemini-cli).
//
// Written against the documented telemetry (docs/telemetry.md upstream)
// with a synthetic fixture (testdata/otlp/gemini-cli-synthetic-*.jsonl);
// replace with a real capture when one exists:
//   - logs carry event.name gemini_cli.* and session.id;
//   - one model call is one gemini_cli.api_response with
//     input_token_count (includes cached_content_token_count),
//     output_token_count, thoughts_token_count, status_code;
//   - failures are gemini_cli.api_error (error_type, status_code) and
//     gemini_cli.tool_call with success=false;
//   - spans follow the GenAI conventions (genaiMapper).
type geminiMapper struct{ genaiMapper }

func geminiUsage(a attrs) (model.Usage, bool) {
	in, ok1 := a.int("input_token_count")
	out, ok2 := a.int("output_token_count")
	if !ok1 && !ok2 {
		return model.Usage{}, false
	}
	cr, _ := a.int("cached_content_token_count")
	rs, _ := a.int("thoughts_token_count")
	unc := in - cr
	if unc < 0 {
		unc = 0
	}
	return model.Usage{InputTokens: unc, OutputTokens: out, CacheReadTokens: cr, ReasoningTokens: rs, Reported: true}, true
}

func (m geminiMapper) event(ev *model.Event, a attrs) {
	m.genaiMapper.event(ev, a)
	if n := a["event.name"]; n != "" {
		ev.Name = n
	}
	ev.Model = a.first("model", "gen_ai.response.model", "gen_ai.request.model")
	switch ev.Name {
	case "gemini_cli.api_response":
		ev.Usage, _ = geminiUsage(a)
		ev.Outcome = model.OutcomeSuccess
		if a["error"] != "" || a["error_type"] != "" {
			ev.Outcome = model.OutcomeError
			setErrorType(a, a["error_type"], a["status_code"], "api_error")
		} else if refused(finishReasons(a, "finish_reason", "finish_reasons")) {
			ev.Outcome = model.OutcomeRefused
		}
	case "gemini_cli.api_error":
		ev.Outcome = model.OutcomeError
		setErrorType(a, a["error_type"], a["status_code"], "api_error")
	case "gemini_cli.tool_call":
		ev.Outcome = model.OutcomeSuccess
		if isFalse(a["success"]) {
			ev.Outcome = model.OutcomeError
			setErrorType(a, a["error_type"], "tool_error")
		}
	}
}
