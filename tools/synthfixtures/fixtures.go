package main

import (
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

const (
	ccSession  = "6a3f0c2e-41d7-4c55-9e0b-2f7a8d1c9b30"
	ccPrompt   = "0b9d2c71-5e3a-4f18-8c6d-7e2a1f4b9c05"
	ccUserID   = "4c1e9a7b2d8f3e6a5b0c9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a"
	cpSession  = "9e2b7c40-1d3a-4b6f-8e5c-2a7d9f0b3c61"
	gmSession  = "d4a8e1f2-6b3c-4e7d-9a0b-1c2d3e4f5a6b"
	gmInstall  = "7f6e5d4c-3b2a-4190-8f7e-6d5c4b3a2190"
	genSession = "c0ffee00-1234-4abc-8def-001122334455"
	// awsDocAccount is the example account id from AWS documentation.
	awsDocAccount = "111122223333"
)

// claudeRefusal: one interaction whose model call was refused.
// api_refusal attributes are from Claude Code 2.1.312's own event code
// (model, request_id, speed, attempt, query_source, effort, has_category,
// has_explanation, category); stop_reason=refusal on the llm_request span
// follows the Messages API.
func claudeRefusal() fixture {
	common := []any{"user.id", ccUserID, "session.id", ccSession, "terminal.type", "xterm-256color"}
	res := []any{"service.name", "claude-code", "service.version", "2.1.312", "host.arch", "arm64", "os.type", "darwin"}

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	put(rl.Resource().Attributes(), res...)
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName("com.anthropic.claude_code.events")
	addLogs(sl,
		logSpec{name: "claude_code.user_prompt", at: 0, trace: 1, span: 1, attrs: append([]any{
			"event.name", "user_prompt", "event.sequence", 0, "prompt.id", ccPrompt, "prompt_length", "41", "prompt", "<REDACTED>"}, common...)},
		logSpec{name: "claude_code.api_refusal", at: 900, trace: 1, span: 1, attrs: append([]any{
			"event.name", "api_refusal", "event.sequence", 1, "prompt.id", ccPrompt, "model", "claude-haiku-5-5",
			"request_id", "req_fx0a1b2c3d4e5f6a7b8c9d0e1f", "speed", "normal", "attempt", "1", "query_source", "sdk",
			"effort", "medium", "has_category", true, "has_explanation", false, "category", "cyber"}, common...)},
	)

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	put(rs.Resource().Attributes(), res...)
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("com.anthropic.claude_code.tracing")
	addSpans(ss, 1,
		spanSpec{id: 2, parent: 1, name: "claude_code.llm_request", start: 50, end: 880, attrs: append([]any{
			"span.type", "llm_request", "gen_ai.system", "anthropic", "gen_ai.provider.name", "anthropic",
			"model", "claude-haiku-5-5", "gen_ai.request.model", "claude-haiku-5-5", "gen_ai.conversation.id", ccSession,
			"llm_request.context", "interaction", "query_source_safe", "sdk", "input_tokens", "12", "output_tokens", "0",
			"cache_read_tokens", "9000", "cache_creation_tokens", "0", "ttft_ms", "610", "duration_ms", "830",
			"success", true, "stop_reason", "refusal", "gen_ai.response.finish_reasons", []string{"refusal"},
			"attempt", "1", "request_id", "req_fx0a1b2c3d4e5f6a7b8c9d0e1f", "gen_ai.response.id", "req_fx0a1b2c3d4e5f6a7b8c9d0e1f",
			"speed", "normal", "effort", "medium"}, common...)},
		spanSpec{id: 1, name: "claude_code.interaction", start: 0, end: 950, attrs: append([]any{
			"span.type", "interaction", "gen_ai.operation.name", "invoke_agent", "gen_ai.provider.name", "anthropic",
			"gen_ai.conversation.id", ccSession, "user_prompt", "<REDACTED>", "user_prompt_length", "41",
			"interaction.sequence", "1", "parent.source", "none", "queued_sends", "0", "interaction.duration_ms", "950"}, common...)},
	)
	return fixture{name: "claude-code-2.1.312-synthetic-api-refusal.jsonl", logs: []plog.Logs{ld}, traces: []ptrace.Traces{td}}
}

// copilotErrors: one interactive Copilot session with a rate-limited chat
// call (status ERROR, error.type), a content-filtered call (refused) and
// the session.shutdown span event with total_premium_requests, which the
// real 1.0.106/1.0.111 captures (prompt mode) never emitted. Attribute
// names of session.shutdown are unverified; confirm with an interactive
// capture.
func copilotErrors() fixture {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	put(rs.Resource().Attributes(), "service.name", "github-copilot", "service.version", "1.0.111-0", "service.instance.id", "copilot-otel-100-0")
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("github.copilot")
	chat := func(id byte, start, end int, extra ...any) spanSpec {
		return spanSpec{id: id, parent: 1, name: "chat claude-haiku-4.5", start: start, end: end, attrs: append([]any{
			"gen_ai.operation.name", "chat", "gen_ai.provider.name", "github", "gen_ai.request.model", "claude-haiku-4.5",
			"gen_ai.conversation.id", cpSession, "github.copilot.initiator", "user", "github.copilot.turn_id", "0"}, extra...)}
	}
	addSpans(ss, 2,
		func() spanSpec {
			s := chat(2, 10, 400, "error.type", "rate_limited", "github.copilot.cost", 0.33)
			s.errStatus = true
			return s
		}(),
		chat(3, 1500, 2600, "gen_ai.response.finish_reasons", []string{"content_filter"}, "gen_ai.response.model", "claude-haiku-4-5-20251001",
			"gen_ai.usage.input_tokens", "18000", "gen_ai.usage.output_tokens", "3", "gen_ai.usage.cache_read.input_tokens", "17000",
			"github.copilot.cost", 0.33, "github.copilot.nano_aiu", 1200000000),
		spanSpec{id: 1, name: "invoke_agent", start: 0, end: 2700, attrs: []any{
			"gen_ai.operation.name", "invoke_agent", "gen_ai.provider.name", "github", "gen_ai.conversation.id", cpSession,
			"enduser.pseudo.id", "0f1e2d3c4b5a69788796a5b4c3d2e1f0", "github.copilot.agent.type", "builtin",
			"gen_ai.usage.input_tokens", "18000", "gen_ai.usage.output_tokens", "3", "github.copilot.nano_aiu", 1200000000,
			"github.copilot.turn_count", "1"},
			events: []eventSpec{
				{name: "github.copilot.user.message", at: 0, attrs: []any{"github.copilot.user.message.source", "user", "github.copilot.user.message.turn_id", "0"}},
				{name: "github.copilot.session.usage_info", at: 2600, attrs: []any{"github.copilot.token_limit", "136000", "github.copilot.current_tokens", "18010", "github.copilot.messages_length", "4"}},
				{name: "github.copilot.mcp.server.lifecycle", at: 5, attrs: []any{"github.copilot.mcp.server.state", "initialized"}},
				{name: "github.copilot.session.shutdown", at: 2700, attrs: []any{"github.copilot.shutdown_type", "routine",
					"github.copilot.total_premium_requests", 2.0, "github.copilot.total_api_duration_ms", "1490",
					"github.copilot.lines_added", "0", "github.copilot.lines_removed", "0", "github.copilot.files_modified_count", "0"}},
			}},
	)
	return fixture{name: "copilot-cli-1.0.111-synthetic-errors-shutdown.jsonl", traces: []ptrace.Traces{td}}
}

// geminiSession: Gemini CLI log events per its documented telemetry
// (gemini_cli.config, user_prompt, api_request, api_response, api_error,
// tool_call) and the gemini_cli.token.usage metric. No Gemini CLI was
// available for a real capture.
func geminiSession() fixture {
	res := []any{"service.name", "gemini-cli", "service.version", "0.18.0", "session.id", gmSession}
	common := []any{"session.id", gmSession, "installation.id", gmInstall}
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	put(rl.Resource().Attributes(), res...)
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName("gemini-cli")
	ev := func(name string, at int, kv ...any) logSpec {
		return logSpec{name: "<REDACTED>", at: at, attrs: append(append([]any{"event.name", name, "event.timestamp", base.Add(msDur(at)).Format("2006-01-02T15:04:05.000Z")}, common...), kv...)}
	}
	addLogs(sl,
		ev("gemini_cli.config", 0, "model", "gemini-2.5-pro", "approval_mode", "default", "log_user_prompts_enabled", false),
		ev("gemini_cli.user_prompt", 100, "prompt_length", "52", "prompt_id", "p-1", "auth_type", "oauth-personal"),
		ev("gemini_cli.api_request", 150, "model", "gemini-2.5-pro", "prompt_id", "p-1"),
		ev("gemini_cli.api_error", 400, "model", "gemini-2.5-pro", "prompt_id", "p-1", "error", "Quota exceeded for quota metric",
			"error_type", "RESOURCE_EXHAUSTED", "status_code", "429", "duration_ms", "250"),
		ev("gemini_cli.api_request", 1500, "model", "gemini-2.5-pro", "prompt_id", "p-1"),
		ev("gemini_cli.api_response", 4200, "model", "gemini-2.5-pro", "prompt_id", "p-1", "status_code", "200", "duration_ms", "2700",
			"input_token_count", "12000", "output_token_count", "420", "cached_content_token_count", "8000",
			"thoughts_token_count", "300", "tool_token_count", "0", "total_token_count", "12720", "finish_reasons", "STOP"),
		ev("gemini_cli.tool_call", 5000, "function_name", "run_shell_command", "function_args", "<REDACTED>",
			"duration_ms", "40", "success", false, "decision", "accept", "error_type", "TOOL_EXECUTION_ERROR", "prompt_id", "p-1"),
	)

	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	put(rm.Resource().Attributes(), res...)
	m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName("gemini_cli.token.usage")
	sum := m.SetEmptySum()
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	sum.SetIsMonotonic(true)
	for _, tc := range []struct {
		typ string
		v   int64
	}{{"input", 12000}, {"output", 420}, {"cache", 8000}, {"thought", 300}} {
		dp := sum.DataPoints().AppendEmpty()
		dp.SetTimestamp(ts(4300))
		dp.SetIntValue(tc.v)
		put(dp.Attributes(), "model", "gemini-2.5-pro", "type", tc.typ, "session.id", gmSession)
	}
	return fixture{name: "gemini-cli-synthetic-session.jsonl", logs: []plog.Logs{ld}, metric: []pmetric.Metrics{md}}
}

// bedrockAccount: a generic GenAI-instrumented agent calling Amazon
// Bedrock, with the semconv cloud.account.id resource attribute (the
// documentation example account). Exercises billing-account mapping of a
// cloud account for a cloud model provider (ADR 0005).
func bedrockAccount() fixture {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	put(rs.Resource().Attributes(), "service.name", "triage-agent", "cloud.provider", "aws", "cloud.platform", "aws_ec2",
		"cloud.region", "us-east-1", "cloud.account.id", awsDocAccount)
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("opentelemetry.instrumentation.botocore")
	addSpans(ss, 3,
		spanSpec{id: 2, parent: 1, name: "chat anthropic.claude-haiku", start: 20, end: 900, attrs: []any{
			"gen_ai.operation.name", "chat", "gen_ai.provider.name", "aws.bedrock", "gen_ai.request.model", "anthropic.claude-haiku",
			"gen_ai.conversation.id", genSession, "gen_ai.usage.input_tokens", "900", "gen_ai.usage.output_tokens", "120",
			"gen_ai.response.finish_reasons", []string{"end_turn"}}},
		spanSpec{id: 1, name: "invoke_agent triage", start: 0, end: 950, attrs: []any{
			"gen_ai.operation.name", "invoke_agent", "gen_ai.agent.name", "triage", "gen_ai.provider.name", "aws.bedrock",
			"gen_ai.conversation.id", genSession}},
	)
	return fixture{name: "genai-synthetic-bedrock-account.jsonl", traces: []ptrace.Traces{td}}
}
