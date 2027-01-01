package normalize_test

import (
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// Phase-0 acceptance: every fixture's spans map to invoke_agent, chat or
// execute_tool, with no unmapped root spans.
func TestFixturesHaveNoUnmappedRoots(t *testing.T) {
	for _, name := range []string{testfixtures.ClaudeCodeTwoSubagents, testfixtures.ClaudeCodeAsyncSubagent, testfixtures.CopilotTaskSubagent} {
		t.Run(name, func(t *testing.T) {
			b := testfixtures.Load(t, name)
			if len(b.Spans) == 0 {
				t.Fatal("no spans")
			}
			for _, s := range b.Spans {
				if s.ParentSpanID == "" && s.Kind != model.KindInvokeAgent {
					t.Errorf("root span %q mapped to %q, want invoke_agent", s.Name, s.Kind)
				}
				if s.Runtime == model.RuntimeUnknown {
					t.Errorf("span %q: unknown runtime", s.Name)
				}
				if s.SessionID == "" {
					t.Errorf("span %q: no session id", s.Name)
				}
			}
		})
	}
}

func count(spans []model.Span, k model.Kind) int {
	n := 0
	for _, s := range spans {
		if s.Kind == k {
			n++
		}
	}
	return n
}

func TestClaudeCodeMapping(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	if got := count(b.Spans, model.KindInvokeAgent); got != 1 {
		t.Errorf("invoke_agent spans = %d, want 1 (one interaction)", got)
	}
	if got := count(b.Spans, model.KindChat); got != 5 {
		t.Errorf("chat spans = %d, want 5", got)
	}
	if got := count(b.Spans, model.KindExecuteTool); got != 3 {
		t.Errorf("execute_tool spans = %d, want 3 (2 Agent + 1 Bash)", got)
	}
	agents := map[string]bool{}
	for _, s := range b.Spans {
		if s.AgentID != "" {
			agents[s.AgentID] = true
			if s.Kind == model.KindChat && s.AgentName != "general-purpose" {
				t.Errorf("subagent span %q: agent name %q", s.Name, s.AgentName)
			}
		}
	}
	if len(agents) != 2 {
		t.Errorf("distinct subagent ids = %d, want 2", len(agents))
	}
	var apiReq int
	for _, e := range b.Events {
		if e.Name == "claude_code.api_request" {
			apiReq++
			if !e.Usage.Reported || e.Usage.CostUSD <= 0 {
				t.Errorf("api_request without usage/cost: %+v", e.Usage)
			}
		}
	}
	if apiReq != 5 {
		t.Errorf("api_request events = %d, want 5", apiReq)
	}
}

func TestCopilotMapping(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CopilotTaskSubagent)
	var explore int
	for _, s := range b.Spans {
		if s.Kind == model.KindInvokeAgent && s.AgentName == "explore" {
			explore++
			if s.ParentSpanID == "" {
				t.Error("explore subagent should nest under the task tool span")
			}
		}
		if s.Kind != model.KindChat && s.Usage.Reported {
			t.Errorf("%s span %q carries usage; aggregates must not be counted", s.Kind, s.Name)
		}
		if s.Kind == model.KindChat && s.Usage.InputTokens+s.Usage.CacheReadTokens+s.Usage.CacheWriteTokens == 0 {
			t.Errorf("chat span %q lost its input tokens", s.Name)
		}
	}
	if explore != 1 {
		t.Errorf("explore invoke_agent spans = %d, want 1", explore)
	}
}
