package normalize_test

import (
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// Real capture: codex exec, one turn, no tools.
func TestCodexSingleTurn(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CodexSingleTurn)
	turns := 0
	var session string
	for _, s := range b.Spans {
		if s.Runtime != model.RuntimeCodex {
			t.Fatalf("span %s runtime %q", s.Name, s.Runtime)
		}
		if s.Kind == model.KindInvokeAgent {
			turns++
			session = s.SessionID
			if s.Usage.Reported {
				t.Error("turn span must not carry usage (aggregate of its calls)")
			}
		}
	}
	if turns != 1 || session == "" {
		t.Fatalf("turns = %d session %q", turns, session)
	}
	// Spans of the turn's trace inherit the conversation id.
	inTurn := 0
	for _, s := range b.Spans {
		if s.SessionID == session {
			inTurn++
		}
	}
	if inTurn < 100 {
		t.Errorf("spans with the conversation id = %d, want the whole turn trace", inTurn)
	}
	var calls []model.Event
	for _, e := range b.Events {
		if e.Usage.Reported {
			calls = append(calls, e)
			if e.Name != "codex.sse_event" || e.Outcome != model.OutcomeSuccess || e.SessionID != session {
				t.Errorf("usage on %s (%s, %q)", e.Name, e.Outcome, e.SessionID)
			}
		}
	}
	if len(calls) != 2 {
		t.Fatalf("model calls = %d, want 2 (prewarm + answer)", len(calls))
	}
	// OpenAI semantics: input_token_count includes cached tokens.
	u := calls[1].Usage
	if u.InputTokens != 12739-10368 || u.CacheReadTokens != 10368 || u.OutputTokens != 5 {
		t.Errorf("usage = %+v", u)
	}
	if calls[1].Model != "gpt-5.6-luna" {
		t.Errorf("model %q", calls[1].Model)
	}
}

// Real capture: the model is not available on the account.
func TestCodexModelNotFound(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CodexModelNotFound)
	var errs []model.Event
	for _, e := range b.Events {
		if e.Outcome == model.OutcomeError {
			errs = append(errs, e)
		}
	}
	if len(errs) != 1 {
		t.Fatalf("error events = %d, want 1", len(errs))
	}
	if e := errs[0]; e.Name != "codex.sse_event" || e.Attributes[model.ErrorTypeAttr] != "model_not_found" || e.Usage.Reported {
		t.Errorf("error event = %s %v", e.Name, e.Attributes)
	}
}

// Synthetic: Gemini CLI events per its documented telemetry.
func TestGeminiSession(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.GeminiSessionSynthetic)
	for _, e := range b.Events {
		if e.Runtime != model.RuntimeGeminiCLI || e.SessionID == "" {
			t.Errorf("%s runtime %q session %q", e.Name, e.Runtime, e.SessionID)
		}
	}
	resp := eventNamed(t, b, "gemini_cli.api_response")[0]
	want := model.Usage{InputTokens: 4000, OutputTokens: 420, CacheReadTokens: 8000, ReasoningTokens: 300, Reported: true}
	if resp.Usage != want || resp.Outcome != model.OutcomeSuccess || resp.Model != "gemini-2.5-pro" {
		t.Errorf("api_response = %+v %q %q", resp.Usage, resp.Outcome, resp.Model)
	}
	apiErr := eventNamed(t, b, "gemini_cli.api_error")[0]
	if apiErr.Outcome != model.OutcomeError || apiErr.Attributes[model.ErrorTypeAttr] != "RESOURCE_EXHAUSTED" {
		t.Errorf("api_error = %q %v", apiErr.Outcome, apiErr.Attributes)
	}
	tool := eventNamed(t, b, "gemini_cli.tool_call")[0]
	if tool.Outcome != model.OutcomeError || tool.Attributes[model.ErrorTypeAttr] != "TOOL_EXECUTION_ERROR" {
		t.Errorf("tool_call = %q %v", tool.Outcome, tool.Attributes)
	}
	reported := 0
	for _, e := range b.Events {
		if e.Usage.Reported {
			reported++
		}
	}
	if reported != 1 {
		t.Errorf("events with usage = %d, want only api_response", reported)
	}
}
