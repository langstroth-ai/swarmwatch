# Telemetry field inventory (phase-0 spike, 2026-11-13)

> **Historical.** Phase-0 spike notes from November 2026, kept for reference. The design that followed is in [DESIGN.md](../DESIGN.md).

What each source actually emitted on a maintainer's machines, captured with
`swarmwatch record` and committed (sanitised) under `testdata/`. This is
the reference the normaliser mappers were written against
(`internal/normalize/{claude,copilot}.go`, `internal/scrape/llamacpp.go`).
Re-check it when a runtime version changes, and add a new fixture.

## Claude Code 2.1.312

Fixtures: `testdata/otlp/claude-code-2.1.312-two-subagents.jsonl`,
`…-async-subagent.jsonl`. Enabled with `CLAUDE_CODE_ENABLE_TELEMETRY=1`,
`CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`, `OTEL_{METRICS,LOGS,TRACES}_EXPORTER=otlp`,
OTLP/gRPC. Resource: `service.name=claude-code`, `service.version`,
`host.arch`, `os.type`, `os.version`. Scopes: `com.anthropic.claude_code`
(metrics), `…claude_code.events` (logs), `…claude_code.tracing` (spans).

**Common attributes on every record** (identity — see Privacy below):
`user.id` (64-hex), `session.id` (UUID), `organization.id`, `user.email`,
`user.account_uuid`, `user.account_id`, `terminal.type`.

**Spans** (one trace per interaction):

| Span | `span.type` | Normalised kind | Key attributes |
|---|---|---|---|
| `claude_code.interaction` | interaction | `invoke_agent` (root) | `gen_ai.operation.name=invoke_agent`, `gen_ai.conversation.id`=session, `interaction.sequence`, `interaction.duration_ms`, `user_prompt` (`<REDACTED>` by default), `user_prompt_length`, `parent.source` (`none` unless `TRACEPARENT` was inherited), `queued_sends` |
| `claude_code.llm_request` | llm_request | `chat` | `model`, `gen_ai.request.model`, `gen_ai.system`/`gen_ai.provider.name=anthropic`, `input_tokens` (**uncached only**), `output_tokens`, `cache_read_tokens`, `cache_creation_tokens`, `ttft_ms`, `first_content_ms`, `duration_ms`, `success`, `attempt`, `stop_reason`, `gen_ai.response.finish_reasons`, `request_id`=`gen_ai.response.id`, `client_request_id`, `effort`, `speed`, `llm_request.context` (`interaction`/`tool`), `query_source_safe` (`sdk`, `agent.builtin.general-purpose`), `agent_id` (subagents) |
| `claude_code.tool` | tool | `execute_tool` | `tool_name`, `gen_ai.tool.name`, `gen_ai.tool.call.id`=`tool_use_id`, `duration_ms`, Bash: `bash_command_class`, `bash_argv0`; `agent_id` (subagents) |
| `claude_code.tool.execution` | tool.execution | other (phase) | `success`, `duration_ms`; **parent of the subagent's spans** when the tool is `Agent` |
| `claude_code.tool.blocked_on_user` | tool.blocked_on_user | other (phase) | `decision` (accept/…), `source` (config/user), `duration_ms` — feeds `blocked_on_user_ms` |

Subagent spans: `agent_id` (17-hex) and `gen_ai.conversation.id = agent_id`;
the session is still in `session.id`. No `parent_agent_id` for subagents of
the main agent.

**Events** (logs; body = event name, `event.name`, `event.sequence`,
`event.timestamp`; `prompt.id` ties events to an interaction; logs carry
trace/span ids):

| Event | Useful attributes |
|---|---|
| `user_prompt` | `prompt_length`, `prompt` (`<REDACTED>`), `prompt.id` |
| `api_request` | `model`, token attrs as on `llm_request` + `cache_creation_{5m,1h}_tokens`, **`cost_usd`**, `cost_usd_micros`, `duration_ms`, `ttft_ms`, `request_id`, `query_source` (`sdk`, `agent:builtin:general-purpose`), `agent.name`, `agent_id` |
| `assistant_response` | `response_length`, `response` (`<REDACTED>`), `model`, `agent_id` |
| `tool_decision` | `tool_name`, `tool_use_id`, `decision`, `source`, `permission_mode`, `agent_id` |
| `tool_result` | `tool_name`, `success`, `duration_ms`, `tool_input_size_bytes`, `tool_result_size_bytes`, `agent_id` |
| `subagent_completed` | `agent_type`, `agent.source`, `is_built_in`, **`is_async`**, `total_tokens`, `total_tool_uses`, `duration_ms`, `model`, `final_model`, `model_swapped`, `agent_id` |
| `mcp_server_connection` | `status` (connected/disconnected), `transport_type`, `server_scope`, `duration_ms` |
| `plugin_loaded`, `managed_settings_resolved` | startup inventory (not used) |

**Metrics** (Sum, **delta** temporality):
`claude_code.session.count` (`start_type`), `claude_code.token.usage`
(`type`=input/output/cacheRead/cacheCreation, `model`, `query_source`=main/subagent,
`agent.name`, `effort`), `claude_code.cost.usage` (USD, same labels),
`claude_code.active_time.total` (s, `type`=cli). No agent id on metrics.

**Errors, refusals, nesting, traces off** (WS1 captures, same version):

- `claude-code-2.1.312-api-error.jsonl` (real; invalid API key, traces on):
  the `llm_request` span ends with status ERROR, `success=false`,
  `status_code=401`, `error_class=invalid_api_key` and a free-text `error`;
  the `api_error` event carries `model`, `error` (free text), `status_code`,
  `duration_ms`, `attempt`, `request_id`, `client_request_id`, `speed`,
  `query_source`, `effort`. `api_retries_exhausted` (`total_attempts`) follows
  when more than one attempt failed. Normalised: outcome `error`,
  `error.type` = `error_class`, else `status_code`; `error` is dropped.
- `claude-code-2.1.312-synthetic-api-refusal.jsonl` (synthetic, shape from
  the CLI's own event code): `api_refusal` with `model`, `request_id`,
  `speed`, `attempt`, `query_source`, `effort`, `has_category`,
  `has_explanation`, `category` (cyber, bio, …); `stop_reason=refusal` on
  the call. Normalised: outcome `refused`.
- `claude-code-2.1.312-nested-subagents.jsonl` (real): a subagent that
  launched its own subagent. The nested one's spans and events carry
  `agent_id` **and** `parent_agent_id` (the launching subagent's id); its
  spans nest under the launching subagent's `Agent` tool → `tool.execution`
  span, exactly like first-level subagents. Assembles to depth 2.
- `claude-code-2.1.312-traces-off-async-subagent.jsonl` (real, beta traces
  off, one background subagent): no spans and no trace context on events;
  `session.id`, `prompt.id`, `agent_id` and `subagent_completed.is_async`
  remain. The completion arrives as a second `user_prompt` (new
  `prompt.id`) of the main agent.

**Still not observed:** `workflow.run_id`, `lines_of_code.count`,
plan-window data (status-line only).

## GitHub Copilot CLI 1.0.106

Fixture: `testdata/otlp/copilot-cli-1.0.106-task-subagent.jsonl`. Enabled
with `COPILOT_OTEL_ENABLED=true` + `OTEL_EXPORTER_OTLP_ENDPOINT`; default
protocol is **OTLP/HTTP JSON**. Resource: `service.name=github-copilot`,
`service.version`, `service.instance.id`. Scope `github.copilot`. **No logs**
(span events instead). Model used for the capture: `claude-haiku-4.5`
(0.33x); the built-in `explore` subagent ran on its own model.

**Spans** (GenAI conventions):

| Span name | Kind | Key attributes |
|---|---|---|
| `invoke_agent` (root, one per turn) | `invoke_agent` | `gen_ai.conversation.id`=session, `enduser.pseudo.id`, `github.copilot.agent.type`, aggregated `gen_ai.usage.*`, `github.copilot.cost`, `github.copilot.nano_aiu`, `github.copilot.turn_count`, `github.copilot.context.mcp_server_names` (hashed) |
| `invoke_agent <name>` (subagent) | `invoke_agent` | `gen_ai.agent.name=explore`; **no agent id** |
| `chat <model>` | `chat` | `gen_ai.request.model`, `gen_ai.response.model`, `gen_ai.usage.input_tokens` (**includes cache**), `…output_tokens`, `…cache_read.input_tokens`, `…cache_write.input_tokens`, `…reasoning.output_tokens`, `gen_ai.response.time_to_first_chunk` (s), `github.copilot.cost` (multiplier), `github.copilot.nano_aiu`, `github.copilot.server_duration`, `github.copilot.initiator` (user/agent/sub-agent), `github.copilot.turn_id`, `github.copilot.interaction_id` |
| `execute_tool <tool>` | `execute_tool` | `gen_ai.tool.name`, `gen_ai.tool.call.id`, `gen_ai.tool.type`; `task` tool: `gen_ai.transfer.target.name` (subagent type); bash: `process.executable.name`, `process.exit.code` |

Span events: `github.copilot.user.message` (`interaction_id`, `turn_id`),
`github.copilot.session.usage_info` (`token_limit`, `current_tokens`,
`messages_length` — **context pressure**), `github.copilot.mcp.server.lifecycle`,
`github.copilot.sandbox.enforcement_state`, `github.copilot.system.notification`
(`type=agent_idle`, `agent_id`, `agent_type`).

**Metrics** (delta): `gen_ai.client.operation.duration`,
`gen_ai.client.inference.{duration,time_to_first_chunk,time_per_output_chunk}`,
`gen_ai.client.inference.operation.{input,output}_tokens` (histograms),
`gen_ai.client.inference.usage.{input,output,cache_read.input,cache_write.input,reasoning.output}_tokens`
(sums) — note these are **not** the semconv `gen_ai.client.token.usage` —
`gen_ai.invoke_agent.{duration,inference_calls,tool_calls}`,
`gen_ai.execute_tool.duration`, `github.copilot.tool.call.{count,duration}`,
`github.copilot.agent.turn.count`, `github.copilot.mcp.server.connection.count`,
`github.copilot.sandbox.operation.count`.

**Not observed:** `session.shutdown` / `total_premium_requests` (prompt
mode exited without it; again with 1.0.111, `copilot-cli-1.0.111-single-turn.jsonl`).
`copilot-cli-1.0.111-synthetic-errors-shutdown.jsonl` models it as a span
event `github.copilot.session.shutdown` (`shutdown_type`,
`total_premium_requests`, …) — names unverified, confirm with an
interactive capture. The same synthetic file has a failed chat (status
ERROR, `error.type`) and a `content_filter` finish reason (refused).
Span events `session.shutdown`, `session.usage_info`,
`system.notification` and `user.message` are normalised into events tied
to their span; MCP lifecycle and sandbox events are not.

**Billing check.** Copilot billing is now "AI credits" (`copilot help
billing`). The CLI printed `AI Credits 3.33` for this run, and the sum of
`github.copilot.nano_aiu` over the four **chat** spans is
3,334,227,500 nano = **3.33 AIU**. So per-chat `nano_aiu / 1e9` is the
credit cost, and summing `invoke_agent` spans too would double-count (the
root `invoke_agent` repeats its own chats' total). `github.copilot.cost` is
the legacy premium-request multiplier (0.33 for haiku, 1 for the subagent's
model).

## OpenAI Codex CLI 0.145.0

Fixtures: `testdata/otlp/codex-0.145.0-single-turn.jsonl` (`codex exec`,
one answer, no tools) and `codex-0.145.0-model-not-found.jsonl` (two runs on
models the ChatGPT plan doesn't serve). Enabled with an `[otel]` table in
`~/.codex/config.toml` (`swarmwatch env codex`): `exporter`,
`trace_exporter`, `metrics_exporter` = `{ otlp-http = { endpoint, protocol } }`,
`log_user_prompt = false`. Resource: `service.name=codex_exec` (the TUI uses
another `codex_*` name), `service.version`, `host.name`, `env`.

- **Logs.** The event name is in `event.name` (the OTLP event name is
  `event <source file:line>`); `conversation.id` is the session. Every
  record carries `user.email` and `user.account_id` (identity-hashed).
  Events: `codex.conversation_starts` (provider, model, reasoning effort,
  approval and sandbox policy, MCP server names), `codex.user_prompt`
  (`prompt_length`, `prompt=[REDACTED]`), `codex.api_request` (HTTP calls,
  e.g. `/models`; `success`, `http.response.status_code`),
  `codex.websocket_connect` / `websocket_request`, `codex.sse_event`,
  `codex.turn_ttft`, `codex.startup_phase`.
- **Model calls** are `codex.sse_event` with `event.kind=response.completed`
  and OpenAI-style counts: `input_token_count` **includes**
  `cached_token_count` and `cache_write_token_count`; `output_token_count`,
  `reasoning_token_count`, `tool_token_count`, `ttft_ms`. The startup
  prewarm is a call too (output 0). A failed call is a `codex.sse_event`
  whose `error.message` is the JSON API error envelope (`code`
  `model_not_found`); `error.type` is taken from its code before redaction
  drops the message.
- **Spans** are the CLI's internal `tracing` spans (~300 for one turn incl.
  startup): `session_task.turn` (one turn; `turn.id`, `model`, aggregated
  `codex.turn.token_usage.*`) → invoke_agent; `try_run_sampling_request`
  (one call attempt) → chat; everything else is other. Only a few spans
  carry the conversation id (`thread_id`, or `thread.id` on
  `session_task.*`); the rest of a turn's trace inherits it. Startup spans in
  their own traces stay session-less.
- **Metrics** (`codex.*`, mostly histograms): `turn.token_usage`,
  `turn.ttft.duration_ms`, `turn.e2e_duration_ms`, `websocket.*`,
  `conversation.turn.count`, startup timings. No account or org id anywhere:
  the plan is configured, not discovered.

## Gemini CLI (synthetic)

No Gemini CLI was available; `testdata/otlp/gemini-cli-synthetic-session.jsonl`
follows the documented telemetry: logs `gemini_cli.config`, `user_prompt`,
`api_request`, `api_response` (`input_token_count` incl.
`cached_content_token_count`, `output_token_count`, `thoughts_token_count`,
`status_code`), `api_error` (`error`, `error_type`, `status_code`),
`tool_call` (`function_name`, `function_args`, `success`, `error_type`);
metric `gemini_cli.token.usage`. Enabled with `GEMINI_TELEMETRY_*` (`swarmwatch
env gemini-cli`), which also turns its default-on prompt logging off.
Replace with a real capture.

## llama.cpp server (builds b11712, b11719)

Fixtures: `testdata/llamacpp/metrics-spec-1slot.prom` (speculative decoding
on, busy history), `metrics-4slot.prom` (fresh), `slots-*.json`,
`props-*.json`. All `llamacpp:` prefixed:

| Metric | Type | Use |
|---|---|---|
| `prompt_tokens_total` | counter | prefill tokens (excludes cached) |
| `prompt_tokens_cached_total` | counter | prefix-cache hits → hit ratio |
| `prompt_seconds_total` | counter | prefill tok/s |
| `tokens_predicted_total`, `tokens_predicted_seconds_total` | counter | decode tok/s |
| `n_decode_total` | counter | decode calls |
| `n_tokens_max` | counter | largest sequence seen |
| `spec_decode_num_{draft_tokens,accepted_tokens,drafts}_total` | counter | acceptance = accepted / draft |
| `spec_decode_num_accepted_tokens_per_pos_total{position}` | counter | acceptance by draft position |
| `prompt_tokens_seconds`, `predicted_tokens_seconds` | gauge | server-side averages |
| `requests_processing`, `requests_deferred` | gauge | busy / queued |
| `n_busy_slots_per_decode` | gauge | batching |

No KV-cache usage gauge (removed upstream) — context pressure comes from
`/slots`: per slot `n_ctx`, `is_processing`, `n_prompt_tokens`,
`next_token[0].n_decoded`, `speculative`. `/props` gives `total_slots`,
`build_info`, `model_alias`, `model_path`. `/v1/models` gives the served
model id.

## Ligus

swarmwatch reads the content-free `ligus facts export --jsonl`, never the
Ligus database; see `ligus-exporter.md` for the superseded phase-0 sketch.
Fixtures (`testdata/ligus/`) are synthetic because real workspaces contain
private content.

## vLLM

No vLLM server in the lab today; the profile (`internal/scrape/vllm.go`)
starts from the documented V1 `vllm:*` names with synthetic fixtures
(`testdata/vllm/metrics-synthetic-t{0,1}.prom`, two engines, a 10 s window),
falling back to older names (`gpu_cache_usage_perc`,
`gpu_prefix_cache_*`, `time_per_output_token_seconds`). Series are summed
over `engine`/`model_name` except KV usage (busiest engine). Replace with a
real capture when one is available.

## Ollama

No `/metrics`; the `ollama` profile polls `/api/ps` (loaded models, `size`,
`size_vram`, `context_length`) into `ollama:*` gauges. Synthetic fixture
`testdata/ollama/ps-synthetic.json` (documented response shape).

## llama.cpp `/slots` polling

The `llamacpp` profile polls `/slots` next to `/metrics` (unless
`"slots": false`; `--no-slots` servers answer 501 and only lose the slot
points) and emits `llamacpp:slots_total`, `slots_busy`,
`context_pressure`, and per-slot `slot_context_tokens`,
`slot_context_used_tokens`, `slot_busy`.

## Privacy observations

- Claude Code sends `user.email`, `user.account_uuid`, `user.account_id`
  and `organization.id` on **every** record by default. Redaction hashes
  emails/account ids with the per-install salt. `organization.id` is
  hashed into a billing account at ingest
  ([ADR 0005](../adr/0005-billing-accounts.md)); never stored raw.
- Prompts and responses are `<REDACTED>` at the source by default (both
  runtimes); swarmwatch drops those keys anyway.
- Copilot sends `enduser.pseudo.id` (hashed) and hashes MCP server names.
