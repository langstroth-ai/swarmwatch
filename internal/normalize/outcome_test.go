package normalize_test

import (
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func spanNamed(t *testing.T, b model.Batch, name string) []model.Span {
	t.Helper()
	var out []model.Span
	for _, s := range b.Spans {
		if s.Name == name {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no span %q", name)
	}
	return out
}

func eventNamed(t *testing.T, b model.Batch, name string) []model.Event {
	t.Helper()
	var out []model.Event
	for _, e := range b.Events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no event %q", name)
	}
	return out
}

// Real capture: Claude Code with an invalid API key (traces on).
func TestClaudeCodeAPIError(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeAPIError)
	sp := spanNamed(t, b, "claude_code.llm_request")[0]
	if sp.Outcome != model.OutcomeError || !sp.StatusError {
		t.Errorf("llm_request outcome %q status error %v, want error", sp.Outcome, sp.StatusError)
	}
	if got := sp.Attributes[model.ErrorTypeAttr]; got != "invalid_api_key" {
		t.Errorf("llm_request error.type = %q, want invalid_api_key (error_class)", got)
	}
	ev := eventNamed(t, b, "claude_code.api_error")[0]
	if ev.Outcome != model.OutcomeError || ev.Attributes[model.ErrorTypeAttr] != "401" {
		t.Errorf("api_error outcome %q error.type %q, want error/401", ev.Outcome, ev.Attributes[model.ErrorTypeAttr])
	}
	if ev.SessionID == "" || ev.SessionID != sp.SessionID {
		t.Errorf("api_error session %q, span session %q", ev.SessionID, sp.SessionID)
	}
	if root := spanNamed(t, b, "claude_code.interaction")[0]; root.Outcome != model.OutcomeUnknown {
		t.Errorf("interaction outcome %q: turn outcome is the assembler's call", root.Outcome)
	}
}

// Synthetic (shape from Claude Code 2.1.312's event code).
func TestClaudeCodeRefusal(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeRefusalSynthetic)
	if sp := spanNamed(t, b, "claude_code.llm_request")[0]; sp.Outcome != model.OutcomeRefused {
		t.Errorf("llm_request with stop_reason=refusal: outcome %q", sp.Outcome)
	}
	ev := eventNamed(t, b, "claude_code.api_refusal")[0]
	if ev.Outcome != model.OutcomeRefused || ev.Attributes[model.ErrorTypeAttr] != "refusal" || ev.Attributes["category"] != "cyber" {
		t.Errorf("api_refusal = %q %v", ev.Outcome, ev.Attributes)
	}
}

func TestClaudeCodeSuccessOutcomes(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	for _, e := range b.Events {
		switch e.Name {
		case "claude_code.api_request", "claude_code.tool_result":
			if e.Outcome != model.OutcomeSuccess {
				t.Errorf("%s outcome %q, want success", e.Name, e.Outcome)
			}
		case "claude_code.user_prompt", "claude_code.assistant_response":
			if e.Outcome != model.OutcomeUnknown {
				t.Errorf("%s outcome %q, want none", e.Name, e.Outcome)
			}
		}
	}
	for _, s := range b.Spans {
		if s.Outcome != model.OutcomeUnknown {
			t.Errorf("span %s outcome %q on a successful run", s.Name, s.Outcome)
		}
	}
}

// Real capture: a subagent that launches its own subagent.
func TestClaudeCodeNestedParentAgent(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeNestedSubagents)
	parents := map[string]string{}
	for _, s := range b.Spans {
		if s.AgentID != "" && s.ParentAgent != "" {
			parents[s.AgentID] = s.ParentAgent
		}
	}
	for _, e := range b.Events {
		if e.AgentID != "" && e.ParentAgent != "" {
			if p, ok := parents[e.AgentID]; ok && p != e.ParentAgent {
				t.Errorf("event and span disagree on parent of %s", e.AgentID)
			}
			parents[e.AgentID] = e.ParentAgent
		}
	}
	if len(parents) != 1 {
		t.Fatalf("agents with parent_agent_id = %v, want exactly the nested one", parents)
	}
	agents := map[string]bool{}
	for _, s := range b.Spans {
		if s.AgentID != "" {
			agents[s.AgentID] = true
		}
	}
	for child, parent := range parents {
		if !agents[parent] || !agents[child] || child == parent {
			t.Errorf("nested %s -> parent %s not both seen as span agents (%v)", child, parent, agents)
		}
	}
}

// Real capture: traces off, one async subagent. Events still carry
// session, prompt and agent ids; nothing has trace context.
func TestClaudeCodeTracesOff(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTracesOff)
	if len(b.Spans) != 0 {
		t.Fatalf("spans = %d with traces off", len(b.Spans))
	}
	var sub, calls int
	for _, e := range b.Events {
		if e.SessionID == "" && e.Name != "claude_code.mcp_server_connection" {
			t.Errorf("%s without session", e.Name)
		}
		if e.TraceID != "" {
			t.Errorf("%s has trace context with traces off", e.Name)
		}
		if e.Name == "claude_code.api_request" {
			calls++
			if e.AgentID != "" {
				sub++
			}
		}
	}
	if calls < 2 || sub < 1 {
		t.Errorf("api_request events = %d (subagent %d), want main and subagent calls", calls, sub)
	}
	if done := eventNamed(t, b, "claude_code.subagent_completed")[0]; done.Attributes["is_async"] != "true" || done.AgentID == "" {
		t.Errorf("subagent_completed = %v", done.Attributes)
	}
}

// Synthetic: Copilot chat failures and span events.
func TestCopilotErrorsAndSpanEvents(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CopilotErrorsSynthetic)
	var errs, refusals int
	for _, s := range b.Spans {
		switch s.Outcome {
		case model.OutcomeError:
			errs++
			if s.Attributes[model.ErrorTypeAttr] != "rate_limited" {
				t.Errorf("error span error.type %q", s.Attributes[model.ErrorTypeAttr])
			}
		case model.OutcomeRefused:
			refusals++
		}
	}
	if errs != 1 || refusals != 1 {
		t.Errorf("errors %d refusals %d, want 1 and 1", errs, refusals)
	}
	names := map[string]model.Event{}
	for _, e := range b.Events {
		names[e.Name] = e
		if e.SessionID == "" || e.TraceID == "" || e.SpanID == "" {
			t.Errorf("span event %s lost its session or span: %+v", e.Name, e)
		}
	}
	for _, want := range []string{"github.copilot.session.shutdown", "github.copilot.session.usage_info", "github.copilot.user.message"} {
		if _, ok := names[want]; !ok {
			t.Errorf("span event %s not normalised (got %v)", want, names)
		}
	}
	if _, ok := names["github.copilot.mcp.server.lifecycle"]; ok {
		t.Error("mcp lifecycle span events should not become events")
	}
	if sd := names["github.copilot.session.shutdown"]; sd.Attributes["github.copilot.total_premium_requests"] != "2" {
		t.Errorf("total_premium_requests = %q", sd.Attributes["github.copilot.total_premium_requests"])
	}
}

// Real capture of a newer Copilot version still maps cleanly.
func TestCopilotSingleTurn(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CopilotSingleTurn)
	if n := count(b.Spans, model.KindChat); n != 1 {
		t.Errorf("chat spans = %d", n)
	}
	for _, s := range b.Spans {
		if s.Runtime != model.RuntimeCopilotCLI || s.SessionID == "" {
			t.Errorf("span %s runtime %q session %q", s.Name, s.Runtime, s.SessionID)
		}
		if s.Outcome != model.OutcomeUnknown {
			t.Errorf("span %s outcome %q", s.Name, s.Outcome)
		}
	}
	if u := eventNamed(t, b, "github.copilot.session.usage_info")[0]; u.Attributes["github.copilot.current_tokens"] == "" {
		t.Error("usage_info lost context pressure")
	}
}
