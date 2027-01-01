package normalize_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// The fixtures are sanitised before they are committed, so replaying them
// cannot catch content that reaches the store. This test sends raw OTLP as
// each runtime would with content capture or logging turned on: Codex and
// Gemini log events, a Copilot user-message span event, a Claude Code
// prompt event, with short free text under content-bearing keys (short
// enough to pass the generic length backstop).
func TestRawRuntimeContentNeverStored(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)

	ld := plog.NewLogs()
	addLog := func(service, event string, attrs map[string]string) {
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("service.name", service)
		lr := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		lr.SetTimestamp(pcommon.Timestamp(1_700_000_000_000_000_000))
		lr.SetEventName(event)
		lr.Attributes().PutStr("event.name", event)
		lr.Attributes().PutStr("session.id", "sess-"+service)
		lr.Attributes().PutStr("conversation.id", "conv-"+service)
		for k, v := range attrs {
			lr.Attributes().PutStr(k, v)
		}
	}
	addLog("codex_exec", "codex.user_prompt", map[string]string{"prompt": "canary-codex-prompt", "prompt_length": "19"})
	addLog("codex_exec", "codex.tool_result", map[string]string{"tool_name": "shell", "arguments": "canary-codex-args", "output": "canary-codex-out"})
	addLog("gemini-cli", "gemini_cli.user_prompt", map[string]string{"prompt": "canary-gemini-prompt"})
	addLog("gemini-cli", "gemini_cli.tool_call", map[string]string{"function_name": "read_file", "function_args": "canary-gemini-args"})
	addLog("gemini-cli", "gemini_cli.api_request", map[string]string{"request_text": "canary-gemini-request"})
	addLog("claude-code", "claude_code.user_prompt", map[string]string{"prompt": "canary-claude-prompt", "prompt_length": "20"})
	addLog("claude-code", "claude_code.tool_result", map[string]string{"tool_name": "Bash", "tool_parameters": "canary-claude-params",
		"tool_input": "canary-claude-input"})
	if err := p.ConsumeLogs(ctx, ld); err != nil {
		t.Fatal(err)
	}

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "github-copilot")
	sp := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{9})
	sp.SetSpanID(pcommon.SpanID{9})
	sp.SetName("invoke_agent")
	sp.Attributes().PutStr("gen_ai.operation.name", "invoke_agent")
	sp.Attributes().PutStr("gen_ai.conversation.id", "sess-copilot")
	sp.Attributes().PutStr("gen_ai.input.messages", "canary-copilot-input")
	ev := sp.Events().AppendEmpty()
	ev.SetName("github.copilot.user.message")
	ev.Attributes().PutStr("github.copilot.user.message.source", "user")
	ev.Attributes().PutStr("github.copilot.user.message.content", "canary-copilot-user-message")
	ev.Attributes().PutStr("github.copilot.user.message.text", "canary-copilot-user-text")
	if err := p.ConsumeTraces(ctx, td); err != nil {
		t.Fatal(err)
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	grep(t, st.DB(), "canary-codex-prompt", "canary-codex-args", "canary-codex-out", "canary-gemini-prompt", "canary-gemini-args", "canary-gemini-request", "canary-claude-prompt", "canary-claude-params", "canary-claude-input", "canary-copilot-input", "canary-copilot-user-message", "canary-copilot-user-text")
}
