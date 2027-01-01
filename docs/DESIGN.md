# swarmwatch design

Status: draft v0.1, 2026-11-13; parts are implemented (see the README's Status
section and [PLAN.md](PLAN.md)).

## 1. Overview

**swarmwatch is observability for agent swarms, not for single LLM calls.** It
ingests the OpenTelemetry that agent CLIs, frameworks and inference servers
already emit, and builds three things from it:

- **Run trees** that cross processes and hosts: who spawned whom, where work
  was handed off, and where a run stalled or fanned out.
- **One cost ledger across three billing models**: API tokens, subscription
  plan windows, and local GPU energy.
- **Turns joined to the hardware they ran on**: the GPU, its KV cache and its
  power draw.

It runs as one binary on a laptop, as a hub for a home lab, and as a
Helm-installed, CRD-aware service on Kubernetes. It is open-source-first
(Apache-2.0 planned).

**What it focuses on:**

1. **The swarm is the unit, not the trace.** The run graph joins spans,
   CLI subagent events, chat hand-offs, workflow stages and A2A calls, even
   when no trace context was propagated.
2. **Cost across billing models.** Metered $, subscription use against plan
   limits (Claude Code 5h/7d windows, Copilot premium requests, Codex
   windows), and kWh × tariff for local compute, all in one ledger.
3. **Turn ↔ hardware correlation.** "This turn was slow because GPU 1's KV
   cache was at 98% and 6 requests were queued," with energy attributed per
   turn.
4. **Laptop to cluster with the same data model.** On Kubernetes it reads
   agent-sandbox, kagent, Agent Substrate and InferencePool objects as
   entities, and takes dollar figures from OpenCost.

## 2. Goals and non-goals

**Goals**

- G1. Per-agent turn metrics:
  - count;
  - outcome: success, error, empty reply, abandoned or timeout;
  - queue time, time-to-start, TTFT and duration;
  - tool calls;
  - proposal outcomes: approve, reject or revise.
- G2. Swarm run trees with timeline, fan-out, depth, critical path and stall
  detection.
- G3. Cost ledger across metered, subscription and compute billing, with
  attribution to agent, run, team and host.
- G4. Local inference health: slots and queue, KV and prefix cache, prompt and
  generation tokens/s, spec-decode acceptance, context pressure. Sources are
  llama.cpp, vLLM, SGLang and Ollama.
- G5. MCP and tool telemetry: latency, errors, server connections, and tools
  dropped by caps or collisions.
- G6. Host liveness, crashes and restarts across machines and k8s nodes.
- G7. Zero-code start: point existing agent CLIs and inference servers at
  swarmwatch with environment variables or one scrape config.
- G8. Kubernetes-native: a Helm chart, an optional operator, CRD discovery,
  GPU attribution and OpenCost.

**Non-goals (v1)**

- Prompt management, evals, datasets and playgrounds. Langfuse, Phoenix and
  Opik do these well; we export to them.
- A general APM or log platform. We only store what the agent views need and
  forward the rest.
- Being a gateway or proxy in the request path. We observe; we don't route.
- Enforcing budgets by blocking calls. We alert. Policy enforcement belongs
  to gateways such as agentgateway and LiteLLM.
- A hosted service. swarmwatch is self-hosted.

## 3. Personas

| Persona | Setup | First questions | Deployment |
|---|---|---|---|
| **Solo with local GPUs** | One or two consumer GPUs running llama.cpp or Ollama; Claude Code, Codex or Copilot CLI on a subscription; maybe Ligus | "Which agent does the work? Am I near my Claude window? What does my GPU cost per day? Why was that turn slow?" | Local single binary |
| **Small team home lab** | Several hosts (GPU desktop, always-on box, edge node), an OpenAI-compatible router in front of workers, existing Prometheus and Grafana, shared Ligus workspace | "Which host or GPU ran this turn? Who's offline? Which workflow stalled? Spend per person and per agent?" | Hub + per-host agent |
| **Platform team on k8s** | GPU node pools, vLLM/llm-d/KServe, agent-sandbox or kagent or Substrate, OpenCost, Prometheus/Mimir, OTel Operator | "Which team's agents use which GPUs? Cost per agent run? Queueing? Audit of what agents did?" | Helm (+ operator) |

## 4. Conventions we build on

The OTel GenAI conventions give a common substrate, but
every `gen_ai.*` signal is still **Development** status. In June 2026 they
moved to their own repo,
[semantic-conventions-genai](https://github.com/open-telemetry/semantic-conventions-genai).
We build on them and keep a normalisation layer
([Dash0 explainer](https://www.dash0.com/knowledge/opentelemetry-genai-semantic-conventions-explained)).
Telemetry sources per runtime: [connecting-agents.md](connecting-agents.md).

## 5. Data model

### 5.1 Entities

| Entity | Identity (stable key) | Notes |
|---|---|---|
| **Agent** | `gen_ai.agent.id`; else `swarmwatch.agent.key` = hash(runtime, agent name, owner scope) | A logical worker, e.g. a Ligus persona, a Claude Code subagent type, a kagent `Agent`, a Substrate actor. **Never keyed on pod or process**, because actors move and processes restart. |
| **Runtime** | `swarmwatch.runtime.name` + version | The harness: claude-code, codex, gemini-cli, copilot-cli, antigravity, ligus, kagent, langgraph, custom. |
| **Model** | `gen_ai.provider.name` + `gen_ai.response.model` (fall back to request model) | `swarmwatch.model.serving` = `api` / `local` / `cluster`. Local models link to an inference endpoint. |
| **Inference endpoint** | URL, or k8s `InferencePool`/`LLMInferenceService` ref | A llama.cpp, vLLM, SGLang or Ollama server, or a gateway in front of them. Has slots, a KV cache and GPUs. |
| **Host** | `host.id` (machine id), or `k8s.node.uid` | `swarmwatch.host.kind` = `device` / `worker` / `node`. Has GPUs, a power source and a tariff. |
| **GPU** | `swarmwatch.gpu.uuid` (vendor UUID, else host + index) | Linked to a host; on k8s, to pods over time intervals. |
| **Session / chat** | `gen_ai.conversation.id`; else runtime session id (`session.id`) | One conversation, CLI session or Ligus chat. |
| **Run** | `swarmwatch.run.id` | A node in the run graph: one agent working on one task. It contains turns. Workflow runs and stages are runs too. |
| **Turn** | span id of `invoke_agent`, or a derived id | One request → reply cycle. Holds outcome, timings and tokens. |
| **Model call** | `chat` / `generate_content` span | Tokens, TTFT, finish reason, endpoint. |
| **Tool call** | `execute_tool` span + `gen_ai.tool.call.id` | Tool name, MCP server, latency, error, blocked-on-user time. |
| **Proposal** | `swarmwatch.proposal.id` | Agent-proposed change or action, with votes, refinements and a terminal outcome. |
| **Cost record** | (subject, billing model, interval) | Derived ledger rows (§8). Not an OTel signal; exported as metrics. |
| **k8s workload objects** | object UID | `Sandbox`, `SandboxClaim`, kagent `Agent`, Substrate `WorkerPool`/`ActorTemplate`, `InferencePool`, `LLMInferenceService`, MCP server CRs, Kueue `Workload`. Watched for metadata and lifecycle (§12). |

### 5.2 The run graph

A trace is not a swarm. Span nesting covers in-process subagents, such as
Claude Code's Agent tool and Copilot's `invoke_agent` → `execute_tool`. It
misses these:

- hand-offs through a chat or log, such as Ligus mentions, where a reply
  answers a message from another agent;
- workflows whose stages run for hours on different hosts;
- A2A or MCP calls that don't propagate `traceparent`;
- CLI subagents that appear only as events (`agent_id`, `parent_agent_id`).

swarmwatch therefore maintains a **run graph**: runs are nodes and typed edges
connect them. Edge kinds:

| Edge | Evidence (in priority order) |
|---|---|
| `spawn` | Span parent/child across agent ids; Claude Code `parent_agent_id`; `swarmwatch.run.parent_id` |
| `handoff` | Span links; Ligus `reply_to_message_id` where the trigger author is an agent; GenAI `a2a` attributes |
| `stage` | `invoke_workflow` span; Ligus `WorkflowRun.nodes`; Claude Code `workflow.run_id` |
| `gate` | Proposal (approval gate) blocking a stage |
| `retry` | Same trigger answered again (regenerate) |

Each edge carries `evidence` (`trace` / `explicit` / `inferred`) and a
confidence. Inferred edges come from heuristics, such as time-window plus
author matching, and the UI renders them dashed. The **tree assembler**
(§6.5) is incremental and idempotent, and tolerates late or out-of-order data.
It reprocesses a run window when an edge arrives late.

Derived per run: depth, fan-out, critical path, total and self cost, and
**stall state**. A run is stalled when it is open, no child is active, and no
progress event has arrived for longer than the policy threshold. Each stall
gets a reason: awaiting a gate, host offline, queued on an endpoint, or
unknown.

### 5.3 Turn outcome and timing

Fields: `swarmwatch.turn.outcome` and the phase timings.

- **Outcome:**
  - `success`;
  - `error` (with `error.type`);
  - `empty` (completed with an empty or whitespace body and no tool calls);
  - `refused` (e.g. `claude_code.api_refusal`);
  - `abandoned` (stream never completed; host died);
  - `timeout`.
- **Timings:**
  - `queue_ms`: trigger → claimed or started. Examples: a Ligus `TurnClaimed`;
    a mention to an agent whose host is offline is queued work.
  - `start_ms`: claim → first output chunk, or first model-call start.
  - `ttft_ms`: from the model-call span, or server TTFT.
  - `blocked_on_user_ms`: e.g. `claude_code.tool.blocked_on_user`.
  - `duration_ms`.

### 5.4 OTel mapping and the `swarmwatch.*` namespace

We **consume and emit** standard `gen_ai.*` where it exists. We add
`swarmwatch.*` only where the conventions have nothing. Normalisation rules:

- Run with `OTEL_SEMCONV_STABILITY_OPT_IN=gen_ai_latest_experimental`
  semantics.
- Pin the schema version we target (currently `gen-ai/1.42.0`), and record
  the observed `schema_url` per resource.
- The normaliser maps older shapes, such as v1.3x attribute names and
  `gen_ai.system` → `gen_ai.provider.name`, onto the pinned version.

| Concept | Standard (Development) | swarmwatch extension |
|---|---|---|
| Agent run | span `invoke_agent`; `gen_ai.agent.{id,name,version}` | `swarmwatch.agent.key`, `swarmwatch.agent.role`, `swarmwatch.run.{id,parent_id,root_id}` |
| Workflow | span `invoke_workflow`; `gen_ai.workflow.name` | `swarmwatch.workflow.{run_id,stage_id,stage_status}` |
| Model call | span `chat`; `gen_ai.usage.{input_tokens,output_tokens,cache_read.input_tokens,reasoning.output_tokens}`; metrics `gen_ai.client.token.usage`, `gen_ai.client.operation.duration`, `…time_to_first_chunk` | `swarmwatch.inference.endpoint`, `swarmwatch.gpu.uuid` (when known), `swarmwatch.attribution.confidence` |
| Server-side | `gen_ai.server.{request.duration,time_to_first_token,time_per_output_token}` | Inference-health gauges (§6.2) under `swarmwatch.inference.*` when we re-emit scraped data |
| Tool call | span `execute_tool`; `gen_ai.tool.{name,call.id,type}`; MCP conventions (`mcp.md`) | `swarmwatch.tool.server`, `swarmwatch.tool.blocked_on_user_ms` |
| Tool selection | none | event `swarmwatch.tools.selected` {offered, dropped_cap, dropped_collision, max}. Ligus's runtime already drops MCP tools over a cap or on name collision. |
| Turn | none beyond the agent span | `swarmwatch.turn.{id,trigger_id,outcome,queue_ms,start_ms}` |
| Proposal | none | events `swarmwatch.proposal.{created,voted,revision_requested,decided,applied}` with `kind`, `status`, `required_approvals`, `revise_count` |
| Hand-off | span links; A2A doc | `swarmwatch.edge.{kind,evidence}` |
| Subscription | none | `swarmwatch.plan.{id,window,used_ratio,resets_at}` |
| Host | `host.*`, `k8s.*`; hardware conventions `hw.gpu.*` (OpenLIT emits `hw.gpu.power.draw`) **[hw.gpu stability unverified]** | `swarmwatch.host.kind`, `swarmwatch.host.boot_id`, `swarmwatch.power.source` |
| k8s agent objects | `k8s.pod.*`, `k8s.namespace.name` | `swarmwatch.k8s.sandbox.{name,uid}`, `swarmwatch.k8s.agent_ref`; pass through Substrate's `ate.actor.uid` |

If the GenAI SIG adopts any `swarmwatch.*` concept, we alias it and deprecate
ours. Upstream proposals are made on their own merits (§15).

### 5.5 Runtime mapping (what each source gives us)

| Source | Turn/agent | Tree | Tokens/cost | Gaps we fill |
|---|---|---|---|---|
| Claude Code | `claude_code.interaction` (beta) → turn; `api_request` events | `agent_id`/`parent_agent_id`, Agent-tool nesting, `workflow.run_id` | `token.usage`, `cost.usage` (list-price estimate) | Plan windows via status-line forwarder; tools are not in metrics |
| Copilot CLI | `invoke_agent` | nesting | tokens; `total_premium_requests` on shutdown; `nano_aiu` (don't sum across spans) | Premium requests vs the monthly allowance (configured) |
| Codex CLI | OTel events | **[unverified]** | tokens via events | Plan windows from `x-codex-*` headers or `account/rateLimits/read` |
| Gemini CLI | `agent_call` spans, `gemini_cli.agent.*` | `gen_ai.conversation.id` | `gen_ai.client.token.usage` | none major |
| Antigravity (agy) | no OTel; print-mode `--output-format stream-json` (init, step_update, result) | conversation id; other conversations' steps as subagents | per model call: input, output, thinking, cache-read tokens | `swarmwatch wrap` turns the stream into GenAI spans (turn, chat, execute_tool); hooks (PreToolUse, PostToolUse, Stop, SessionStart) carry no tokens and are not used; interactive sessions are not observable |
| Ligus | facts export (§6.3) | reply trigger ids, workflow stages, proposals | none (Ligus records no tokens) | Tokens via the runtime's own OTel, joined on time and agent |
| kagent / agentgateway | OTel traces, tokens, cost | span nesting + A2A | yes | k8s entity join |

## 6. Ingestion

Every input becomes OTLP inside one pipeline: an **OpenTelemetry Collector
distribution** built with the collector builder (`ocb`), embedded in the
swarmwatch binary.

> **Superseded for the single binary** by
> [ADR 0001](adr/0001-otlp-ingest-without-full-collector.md): the spike
> measured the Collector with `prometheusreceiver` at 101 MB, over the
> 80 MB budget. The binary has its own OTLP receiver on collector `pdata`;
> processors stay collector-compatible for an optional k8s gateway distro.

```
 agents / CLIs ──OTLP──┐
 Ligus exporter ─OTLP──┤                    ┌─> normalise ─> redact ─> k8s/host enrich
 inference servers <─scrape (prometheus)───┤                                 │
 GPU/power exporters <─scrape──────────────┤                    attribution join (turn↔endpoint↔GPU)
 k8s API (CRDs, kube-state) <─watch────────┘                                 │
                                                  run-graph assembler ─> cost engine ─> store
                                                                                     └─> /metrics, OTLP export
```

### 6.1 OTLP

- Receiver: gRPC on :4317 and HTTP on :4318, with tenant resolution from a
  bearer token. Single-tenant uses one token.
- swarmwatch processors, all Go collector components:
  1. `genainorm`: semconv normalisation and runtime-specific mapping (§5.5).
  2. `redact`: drop or hash content attributes and events by policy (§11).
  3. `k8sattributes` (upstream) and `resourcedetection` (upstream).
  4. `swarmattr`: assigns `swarmwatch.run.*` and turn ids, and builds edges.
- Exporters: the internal store, plus an optional fan-out to an external OTLP
  backend so users keep Langfuse, Tempo or Datadog. We complement them; we
  don't replace them.

### 6.2 Prometheus scraping of inference servers

Built-in scrape profiles, each mapped to `swarmwatch.inference.*`:

| Server | Health signals |
|---|---|
| llama.cpp (`--metrics`, `/slots`) | `requests_processing`, `requests_deferred`, busy slots; prompt/gen tokens/s from `*_seconds_total`; prefix-cache hit ratio from `prompt_tokens_cached_total`; spec-decode acceptance = `spec_decode_num_accepted_tokens_total / spec_decode_num_draft_tokens_total`; context pressure from `/slots` `n_ctx` vs `n_decoded`. KV-usage gauges were removed upstream, so we derive pressure from `/slots`. |
| vLLM | `num_requests_{running,waiting}`, `kv_cache_usage_perc`, `num_preemptions`, prefix-cache hits/queries, TTFT, ITL, queue/prefill/decode time, `spec_decode_*` |
| SGLang | `token_usage`, `cache_hit_rate`, `spec_accept_rate`, queue |
| Ollama | No `/metrics` today, so we use a poller: `/api/ps` (loaded models, VRAM) and per-response timing fields from a passive proxy or the agent's span |
| Gateways (LiteLLM, agentgateway, OpenAI-compatible routers) | Per-backend up, inflight, failures, routing reason; LiteLLM spend and budgets |
| GPU and power | DCGM, AMD device-metrics-exporter, node_exporter hwmon (consumer AMD), LibreHardwareMonitor on Windows, smart plugs, board sensors on edge devices |

**Federate, don't duplicate.** If the user already runs Prometheus, swarmwatch
can query it via PromQL instead of scraping. This is common: the reference
home lab already has Prometheus recording rules for power and cost. Either
way the health view is the same.

### 6.3 Ligus exporter

Ligus, short for *ligustica* (the Italian honeybee), is one source among many
and is never required.

**Boundary (maintainer decision).** swarmwatch consumes Ligus **only** through
Ligus's content-free facts export, `ligus facts export --jsonl --since
<cursor>` (schema `ligus.facts.v1`: ids, enums, numbers and timestamps). It
never opens `ligus.db`, never reads or re-folds the signed event log, never
holds a message, proposal or prompt body in memory, and never feeds Ligus
authorization. `internal/ligus` imports no database driver (a test enforces
it), and file sources refuse a SQLite file.

- **Sources** (`internal/ligus/source.go`). `swarmwatch ligus` runs the
  Ligus CLI on the member device every `-interval` (`-ligus` names the
  binary; `LIGUS_DATA_DIR` and the rest of the environment pass through).
  `-facts` reads instead a JSONL file the operator appends exports to (by
  byte offset), a directory of `*.jsonl` export files (each once, in name
  order), or `-` for stdin.
- **Cursor.** Each export ends with a `cursor` line; its value is the next
  `--since`. The position (cursor, file offset or file name) is saved with
  the mapper state in `ligus_checkpoints`, atomically with the rows.
- **Fail closed.** A line whose `schema` is not `ligus.facts.v1` fails the
  whole read: nothing from it is committed, the mapper is restored from the
  checkpoint, and `Run` stops. Kinds this reader doesn't know within v1 are
  counted and ignored (the schema may gain kinds).
- **Identities are never stored raw.** Ligus already exports device ids and
  the workspace as short hashes; swarmwatch replaces every workspace, agent,
  device, host and lease-holder value with its keyed pseudonym at decode
  (`pseudo.go`: UUIDv8 of an HMAC under the install salt). Agents are named
  by `AgentLabel`, never a display name. Strings that should be ids or enums
  are checked again (`sanitize.go`): anything else becomes `other` or an
  opaque keyed hash. Attributes this reader doesn't use are dropped.
  A workspace-scope lease's scope id (scope_id_hash, or in older exports
  the raw workspace id, hashed the same way first) becomes the
  workspace's pseudonym; a guard decision's source is kept only when it is
  `relay`, `worker`, `bearer` or an MCP server name, and is otherwise
  pseudonymised like a device.
- **Running the CLI.** The cursor is checked (`c1.<n>.<n>.<n>[.<n>]` or
  unix ms) before it is saved or passed as `--since`; a malformed one fails
  the read. The Ligus CLI runs with the exporter's environment minus every
  `SWARMWATCH_*` variable (tokens). File sources open without blocking on a
  FIFO; directory entries are opened without following symlinks; a facts
  file replaced by a longer one is detected by its head and read from the
  start.
- **Derived state is Ligus's.** State facts carry what the exporting
  device's own fold derived (a proposal's status, a workflow's and each
  stage's status). The mapper compares each observation with the last and
  reports what changed; it never recomputes a status.

| Fact kind | swarmwatch |
|---|---|
| `reply` (state: ids, role, kind, runtime, trigger and trigger role, claim host, streaming, tool-call count, output size) | Turn rows and runs; `invoke_agent` span when seen finished (`empty` with no output and no tool call); `abandoned` when the output stops growing for `-stale`; `handoff` edge when the trigger is another agent's reply |
| `turn` (measurement, running device only) | Turn duration and `error` outcome; task class, role, experiment arm and parcel tags on the completion event |
| `proposal` (state: kind, Ligus's status, vote / change-request / comment counts, diff line and file counts, version chain, set, task class, reverted, stale) | Proposal rows; created, voted (one per new up- or down-vote), revision requested, decided, applied, reverted, stale events |
| `workflowRun`, `workflowStage` (state: status, times, lease epoch; node id, kind, dependencies, attempts, turn, gate proposal) | Workflow and stage runs, `invoke_workflow` spans, `stage` and `gate` edges, stall detection on `awaitingApproval` |
| `agent`, `host` (state, from the workspace config log) | Agent and host rows; one missing from a newer observation is marked removed |
| `lease` (state) | Coordinator claim (as a heartbeat, beat `e<epoch>.claim`) and release |
| `guardSignal` (device-local) | Heartbeats and receipts, fencing, guard decisions, tool selection, hygiene, worktree states, progress, throttles |
| `touch`, `progress`, `edgeWait`, `routeStop` (measurements) | Workspace touches (opaque keys), progress, edge waits, route stops |
| `toolCall` | Not mapped yet |

- **Gap: tokens.** Ligus records no tokens or model-call timings. The
  exporter joins with the runtime's own OTel (e.g. Claude Code) by agent and
  time window, marked `inferred`.
- **Lost by moving to facts** (what the event-log reader had):
  - Exact event times for state changes. A vote, decision, status change
    or first output is timed when the export observed it, so its time is as
    coarse as `-interval` (an entity's own times, such as a proposal's
    creation or a run's last update, are exact). The claim time is not
    exported: queue time runs to the reply's creation.
  - Per-vote detail: the voter's role and which agent voted.
  - Removed replies, so no `turn.removed` events and no `retry` edges; a
    removed in-flight reply ends as `abandoned`.
  - Per-tool `execute_tool` spans: replies carry a tool-call count only.
  - Workflow definition and stage names: runs are labelled by definition
    id, stages by node id.
  - Self-reports and report-tool claims on Ligus messages.
  - Route decisions, hand-off cards, recruits, proposal-set rounds, quorum,
    scout assessments, preflight and decisions, dearth mode, join approvals
    and lockdowns: they are signed-log events with no facts kind yet.
  - Archived chats are not known, so the dashboard counts them.
  - An agent or host that leaves an otherwise empty roster is not seen as
    removed.
  - Measurements and guard signals come from the exporting device only;
    run one reader per device for every device's view. State facts are
    what that device's projection holds, which includes synced chats.

### 6.4 CLI agents

- `swarmwatch env <runtime>` prints the exact environment or config for a
  runtime. Examples:
  - Claude Code: `CLAUDE_CODE_ENABLE_TELEMETRY=1`,
    `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`, the OTLP endpoint and protocol.
  - Copilot: `COPILOT_OTEL_ENABLED=true`.
  - Codex: an `[otel]` block, which must merge into the existing table and not
    duplicate it.
  - Gemini: `telemetry` settings.
- Content gates stay off.
- `swarmwatch wrap -- <cli>` sets these for one process and stamps
  `swarmwatch.run.parent_id` when it is launched from inside another
  agent's run, via `TRACEPARENT` / `SWARMWATCH_RUN_ID`.
- **Plan windows:**
  - A Claude Code status-line forwarder posts `rate_limits.*` to the local
    receiver.
  - A Codex headers or app-server reader.
  - The Copilot billing usage API, polled with a token.
  - Antigravity `/usage` scraping, best effort and off by default.

### 6.5 Correlating a turn with the GPU it ran on

The attribution chain is turn → model call → endpoint → backend → GPU(s).

1. **Exact.** The inference server or gateway emits a span (vLLM
   `--otlp-traces-endpoint`, agentgateway, an instrumented router) that is a
   child of the model-call span via `traceparent`. The backend id comes from
   that span. On k8s, `k8sattributes` adds pod and node, and DCGM or AMD
   exporter `pod` labels map the pod to GPUs.
2. **Explicit.** The gateway returns a backend header, or logs request id →
   worker. swarmwatch ships a tiny OpenAI-compatible **tap**: an optional
   pass-through that adds `traceparent` and records the backend. It is
   opt-in, because by default we stay out of the request path.
3. **Inferred.** Exactly one endpoint serves that model in the window, or
   the endpoint's token counters moved by the turn's token count. Marked
   `inferred` with a confidence score.

Substrate-style actors, warm pools and claims mean **agent ≠ pod**. Pod and
GPU usage is time-sliced onto whichever agent identity owned the pod in each
interval, using `ate.actor.uid` or the Sandbox or claim UID.

### 6.6 Hosts, crashes and restarts

- **Liveness.** `swarmwatch agent` sends a heartbeat. We also read Ligus
  `last_seen`, k8s node conditions, and scrape `up`.
- **Restarts.** A change in `process.start_time` or `swarmwatch.host.boot_id`
  without a preceding clean `session.shutdown` counts as a **crash**. A
  shutdown followed by a start is a restart. On k8s we use kube-state
  `restart_count` and the last-terminated reason (OOMKilled and so on).
- **Effect on runs.** Open runs on a host that goes down move to
  `abandoned`, or to `queued` for Ligus agents whose work is held until the
  host returns. That is the "where did it stall" answer.

## 7. Storage

One storage interface (`store.Spans`, `store.Runs`, `store.Series`,
`store.Ledger`) with a backend per tier.

| Tier | Options | Trade-offs | **Default** |
|---|---|---|---|
| Local (one machine; ~10⁴–10⁶ spans/day) | SQLite (pure-Go driver, WAL); DuckDB (columnar, fast aggregations, needs cgo); files + Parquet | SQLite: no cgo, trivial cross-compiling, single file, fine at this volume with rollup tables. DuckDB: better ad-hoc analytics, but cgo complicates static builds for darwin/linux/arm64/windows. | **SQLite** (rollups + 30-day raw retention). Parquet export for DuckDB users. |
| Distributed (home lab; ~10⁶–10⁷/day) | Same hub + SQLite; hub + external Prometheus/VictoriaMetrics for series; ClickHouse | Most labs already run Prometheus. One SQLite writer on the hub handles this volume; per-host agents buffer to disk. | **Hub on SQLite** for spans, runs and ledger. **Series stay in the user's Prometheus or VictoriaMetrics when present** (query, don't copy), else embedded downsampled series. |
| Cloud / k8s (≥10⁷/day, multi-team) | ClickHouse; Tempo + Loki + Mimir; Postgres | ClickHouse handles high-cardinality aggregation (leaderboards, cost by agent × team × model) and tree queries with one store; it is the choice of Langfuse, SigNoz, Laminar and others. Tempo is cheap for traces but weak at attribute aggregation; run trees would need whole-trace fetches plus a second index. | **ClickHouse** (spans, runs, ledger, rollups) + **existing Prometheus-compatible TSDB** for series. Tempo/Loki remain export targets. |

Schema notes:

- Spans are stored lean, with attributes in a map column plus promoted
  columns for agent, run, model, endpoint, outcome and tokens.
- Content goes in a separate table with its own TTL and access policy.
- Runs and edges are mutable rows, keyed by `run_id`, with version
  `updated_at`.
- Ledger rows are append-only with corrections, never updates, so audit
  export stays sound.

## 8. Cost engine

Every cost record has the form `{subject (turn/run/agent/host/namespace),
billing_model, quantity, unit, rate, amount_usd, confidence, source,
interval}`.

### 8.1 Metered (API)

- tokens × price. Prices come from a **versioned price table**:
  - seeded from LiteLLM's MIT `model_prices_and_context_window.json`;
  - overridable per provider or contract (discounts, batch);
  - covering cache read/write and reasoning tokens.
- Where a runtime reports its own estimate (`claude_code.cost.usage`), we
  store both and show the delta.
- Prices are effective-dated so that historical cost doesn't change when the
  table updates.

### 8.2 Subscription

Plans are config entries in a **plan catalog**, and none of them is
hard-coded truth. A plan has:

- `id`;
- `price/period`;
- windows such as Claude 5h and 7d, or a Copilot monthly premium-request
  allowance;
- a unit (percent, requests, turns).

Two outputs:

- **Usage vs limit:** `used_ratio` per window, from the plan-window readers
  (§6.4) or from counting units ourselves (premium requests,
  `nano_aiu`-derived).
- **Effective cost:** the plan price amortised over the period and allocated
  to agents by their share of units consumed. We also show the "API-equivalent
  value" (tokens × list price) to answer "is my subscription worth it?".
  These two figures are labelled differently and never summed.

### 8.3 Compute (local and cluster)

- **Energy model, local and home lab.** Per host:
  - `P_host(t) = (Σ GPU package power + CPU package power + base overhead) / PSU efficiency`.
  - When a wall meter or smart plug exists, that reading wins.
  - Energy `E = ∫P dt`; cost = `E × tariff(t)`. Tariffs support
    time-of-use and seasonal rates, plus an optional on-site solar share
    that offsets grid kWh.
  - This mirrors recording rules already proven in the reference home lab:
    GPU + CPU package power plus overhead, divided by efficiency; seasonal
    rate; solar share from an inverter gateway.
- **Attribution to turns.** Over each interval, a GPU's energy is split
  across the requests it served, weighted by work:
  - `w = α·prompt_tokens_uncached + β·generated_tokens`;
  - the default α/β ratio comes from measured prefill vs decode throughput
    per endpoint;
  - fallback weighting is by busy-slot seconds.
  - **Idle energy** goes to an `idle` bucket per host. It can optionally be
    spread proportionally, the same choice OpenCost offers.
  - Optional **hardware amortisation** (`capex / lifetime-hours`) is a
    separate line.
- **Kubernetes.** **OpenCost is the source of truth for $**:
  - Allocation API (`/allocation/compute`) for pod and namespace GPU/CPU/RAM
    cost.
  - Since 1.121, `llm_cost_per_million_tokens` and `llm_total_hourly_cost`
    per model.
  - swarmwatch adds the missing join from pod-interval cost to agent, run and
    turn.
  - Energy from DCGM `DCGM_FI_DEV_POWER_USAGE` / `…TOTAL_ENERGY_CONSUMPTION`
    or AMD `gpu_power_usage` / `gpu_energy_consumed` is an optional
    sustainability view, not a second dollar figure.
- **Fractional GPUs.** HAMi or MIG fractions use the allocation fraction
  reported by the exporter or OpenCost.

### 8.4 Roll-ups

Cost is rolled up by turn → run → swarm (root run) → agent → team/namespace →
billing model, for any time window. The cost breakdown in the UI starts from
here. Today: the ledger, breakdowns, and simple threshold alerts. Planned:
budgets with chargeback/showback, policy alerts on spend, and finance
exports.

## 9. UI

**Recommendation: do both, in sequence.** Ship **Grafana dashboards** (JSON,
provisioned) in phase 1, because the home-lab and platform personas live in
Grafana. Build **our own web UI** for the views Grafana can't do well:

- **Swarm view.** Tree and timeline (a Gantt of runs on the critical path)
  with fan-out and depth.
  - Inferred edges are dashed; stalled nodes are flagged with a reason.
  - Click a turn to see model calls, tools, endpoint, GPU and cost.
  - Replay mode scrubs time.
- **Agent leaderboard.** Turns, success/error/empty/refused rates, p50/p95
  queue, start and TTFT, tools per turn, proposals approved/rejected/revised
  (approval rate, revise loops), and cost per successful turn.
- **Cost breakdown.** Stacked by billing model, with the subscription windows
  as gauges ("Claude 7d: 64%, resets Thu 09:00"), energy $ and kWh per host,
  and API-equivalent value vs plan price.
- **Inference health.** Per endpoint and GPU: slots, queue, KV and prefix
  cache, tokens/s, spec-decode acceptance, context pressure. Turn-latency
  overlays tie these back to agents.
- **Hosts.** Online/offline, crashes and restarts, the agents on each host,
  and GPUs.
- **Alerts.** Active alerts and history.
- **Agent names.** Agents are shown by the label the store holds. A Ligus
  agent's label is `agent-<6 hex>`, derived from its keyed pseudonym
  (§11); its display name is never stored. A viewer can give any label an
  alias ("Name agents in this browser" on the Agents page). Aliases are
  kept in the browser's `localStorage` only, are never sent to the server,
  and are not shared with other viewers; every view shows the alias with
  the label on hover (`ui/src/aliases.tsx`). Shared, server-side names
  would put identifying names back in the store, so there are none.

Stack: React + TypeScript, built with Vite, embedded in the Go binary with
`go:embed`. Tree layout uses ELK (elkjs) and charts use a light library.

A **Grafana app plugin** that embeds the swarm view is a later option, built
only if users ask for it. Grafana is AGPL, but plugins can carry
their own license; check this before building one. We also expose our
aggregates as Prometheus metrics (`swarmwatch_agent_turns_total{outcome}`,
`swarmwatch_cost_usd_total{billing_model}`, …) so any dashboard tool works.

## 10. Alerting

- **Built-in rule engine**. It evaluates against the store and series:
  - agent error rate or empty-reply rate above X over a window;
  - p95 queue or start time above X;
  - run stalled longer than T (with reason);
  - fan-out or depth above policy (runaway swarm);
  - plan window at 80% or 95%, or projected exhaustion before reset;
  - daily spend above X;
  - host offline, crash loop;
  - KV cache above 95% for 5 minutes;
  - prefix-cache hit ratio collapse (for example after a compaction rewrote
    the system prompt);
  - spec-decode acceptance drop;
  - MCP server error rate, or tools dropped by cap.
- **Notifiers:** webhook, ntfy, Slack, email.
- **Export.** We generate Prometheus rule files for Alertmanager users, so
  they keep a single alert router.
- **Hardware alerts** (temperature, fans) stay in the user's existing stack.
  We don't re-implement them.

## 11. Privacy and security

- **Content capture is off by default everywhere.**
  - We never set runtime content flags such as `OTEL_LOG_USER_PROMPTS` or
    `OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT`.
  - The `redact` processor drops `gen_ai.input/output.messages`,
    `tool.output` and similar, even if a source sends them.
  - **Allowlist, fail closed.** Every span and event attribute and every
    metric label must be on the `redact` allowlist
    (`internal/redact/allowlist.go`) with a value of the expected shape (a
    short name or id, a number, a boolean, a short code, a list of ids, or
    for `decision` one of a fixed set); anything else is dropped whatever
    its key, so a runtime that adds a new free-text attribute is dropped
    before anyone notices it. The list is what the run graph, ledger,
    colony views, API and UI read (a test checks every `Attr*` constant in
    the code against it) plus low-cardinality fixture metadata (versions,
    OS, token counts). Keys ending in a counter or duration suffix
    (`_tokens`, `_ms`, `_count`, ...) are kept only with a numeric value.
    OTLP metric labels have a shorter list (they roll up into hourly series
    kept for good). Scraped Prometheus labels have their own list (inference
    servers, gateways, GPU and power exporters); gateway identity labels
    (`end_user`, `user`, `team_alias`, `api_key_alias`) are kept only
    hashed. Labels that the operator's power metrics, alert rules and
    homeostasis bands match on, and `serve -keep-metric-labels`, are added.
    `internal/redact/privacy_test.go` pushes a sentinel under every key
    seen to leak, under unknown and nested keys, as labels, names and log
    bodies, through every runtime's fixtures, the scrape path and the Ligus
    exporter, and greps the SQLite file (rollups included) for it.
  - **Record names.** Span, event and metric names and the model, agent and
    tool name fields are part of the schema (`chat gpt-4o`, `execute_tool
    bash`), so they are bounded rather than allowlisted: a name longer than
    128 bytes, with a control character or more than three spaces becomes
    `[redacted]`, and credential-shaped substrings are masked. A log body
    becomes the event name only when it is a dotted identifier under a known
    runtime namespace or the sender's own service name. A short single-word
    name that embeds content is still stored: do not enable runtime options
    that put prompts into span names.
  - **Existing data.** When the allowlist tightens, `sqlite.ScrubVersion`
    is bumped; `serve` re-applies the policy to stored rows on its next
    start (spans and events, metric points and rollups, alerts) and VACUUMs
    the file when the volume has room. `swarmwatch scrub -vacuum` does the
    same with serve stopped. Backups taken earlier still hold the old
    values.
  - Opt-in is per tenant, per source and per agent. Captured content gets
    regex/PII redaction and its own TTL and table.
- **Identifiers. Rule: hash everything identifying; keep only opaque
  keyed ids.** Nothing that identifies a person, a device, a host or an
  agent is stored raw. It is replaced at ingest by a keyed hash (HMAC under
  the per-install or per-tenant key derived from the install salt), so
  joins still work inside one install but the value can't be recovered or
  tested against a candidate list, and two installs can't be correlated.
  - User emails and account ids arrive by default from some sources (Claude
    Code adds `user.email` when available). They are hashed with the tenant
    salt (`h:` prefix); `KeepIdentity` is an explicit, per-deployment
    opt-out.
  - **Ligus ids (maintainer decision O4).** Every Ligus device id, host id,
    agent id, member/actor id and coordinator lease holder is replaced, as
    soon as the exporter decodes an envelope or guard signal and before
    anything is folded, by `PseudoID = UUIDv8(HMAC-SHA256(IdentKey(salt),
    "ligus|id|" + raw))` (`internal/ligus/pseudo.go`). It is the same keyed
    scheme as the exporter's opaque hash of free-text values (SEC-06,
    `x:<hash>`), under its own domain label. Because the raw id never gets
    past the decoder, the fold state and checkpoint, spans, events, run
    ids, edge hints, `ligus_*` rows, colony views, claims, alerts and
    metrics all carry one consistent pseudonym per id. The UUIDv8 shape
    (Ligus mints v4 ids and v5 config session ids, never v8) marks it as a
    swarmwatch pseudonym.
  - **Agent display names are not stored.** A person can name an agent
    after themselves or a customer, so names are dropped with the raw ids.
    Agents are shown by `agent-<6 hex>`, a label derived from the
    pseudonym (`primary` for a chat's primary runtime); the label is never a
    key (rows join on the pseudonym). Names a viewer wants are local
    aliases in the browser (§9). Workflow and stage names (definition
    labels, not agents) are kept.
  - Chat, message, proposal, workflow-run and workspace ids are opaque
    random ids that identify no one; they stay as they are, and run, span
    and trace ids derived from them are plain hashes.
  - Rows written before O4 held raw Ligus ids; migration
    `0904_ligus_pseudonymous_ids.sql` drops them and the exporter's
    checkpoint, so the exporter re-reads the Ligus log and rebuilds them
    (history older than the log is lost, accepted).
  - Every DB-grep canary test (content, billing ids, and the Ligus identity
    canaries planted in the `testdata/ligus` facts exports) asserts the raw value appears
    nowhere in the store, checkpoint included.
  - Exception (maintainer decision, ADR 0005): provider org/account ids such as
    Claude Code's `organization.id` are never kept. They are HMAC-hashed
    with a per-tenant key into billing accounts at ingest; unknown ones are
    dropped.
  - File paths and repo names are dropped by default.
- **Transport.** TLS on OTLP when not on localhost. Ingest tokens are
  per-source and revocable. The local tier binds to localhost unless told
  otherwise.
- **Ligus.** The exporter reads only Ligus's content-free facts export on a
  member device (§6.3): no database, no event log, nothing decrypted, and
  nothing reaches Ligus's relay. Its workspace, device, host, agent and
  lease-holder ids are pseudonymised as above.
- **Tenancy and RBAC.**
  - **Today:** single tenant, viewer/editor/admin roles enforced on every
    API route and `/metrics`, ingest tokens, and four API auth modes: none
    (single user, loopback or port-forward only), static role tokens, OIDC
    login (any provider), and a trusted auth proxy (oauth2-proxy). See
    [ADR 0007](adr/0007-api-auth.md).
  - **Planned:** multi-tenancy (tenant column enforced in every query),
    SCIM provisioning, custom roles, and namespace-scoped visibility on k8s via
    `SubjectAccessReview`. "You see agents in namespaces you can `get` pods
    in."
  - **Planned:** audit retention and export (signed, append-only ledger and
    run-graph snapshots).
- **Supply chain.** Signed images (cosign), an SBOM, and a minimal distroless
  image.

## 12. Cloud-native ecosystem

Written after KubeCon NA 2026 (Nov 9–12, Salt Lake City). Sources are in the
list at the end of this document.

**What was trending.** New CNCF Sandbox projects include Agent Substrate,
llm-d, OpenShell and KubeRay. Kubeflow and OpenTelemetry graduated in 2026.
Talks centred on sandboxing untrusted agents, agent identity, density ("one
pod per agent" doesn't scale), and inference routing and cost.
**Observability of agent fleets was a stated need with no dedicated project
or working group I could find.** That is our opening. This rests on recaps,
not recordings.

**Viability verdicts:**

| Project | Verdict | How swarmwatch uses it |
|---|---|---|
| OTel Collector + Operator (Graduated) | **Build on** | Our pipeline is a collector distro. The operator's `Instrumentation` CRD injects opentelemetry-python-genai into Python agents. |
| OpenCost (Incubating) | **Build on** | Dollars on k8s: Allocation API + `llm_*` cost metrics; we add the agent and run join. |
| DCGM / AMD device-metrics exporters | **Build on (scrape)** | GPU power, utilisation and memory, with pod labels; energy view. |
| agent-sandbox (k8s-sigs, v1.0.x) | **Watch** | `Sandbox`/`SandboxClaim` = agent-session entity; lifecycle metrics (suspend/resume) feed stall reasons. |
| Gateway API Inference Ext. (`InferencePool` v1) + llm-d (Sandbox, 1.0) | **Watch + scrape** | `InferencePool` = endpoint entity; EPP `inference_objective_*` and pool KV utilisation; vLLM metrics. |
| KServe (Incubating) | **Watch** | `InferenceService`/`LLMInferenceService` as model entities. |
| kagent (Sandbox, 1.0) | **Watch + ingest** | `Agent`/`MCPServer`/`RemoteMCPServer` entities; its OTel traces. |
| agentgateway (LF/AAIF) | **Ingest** | The best span source for LLM, MCP and A2A traffic, plus token cost. |
| Agent Substrate (Google; reports 1.0 + CNCF Sandbox) | **Watch + ingest, experimental** | Real, Apache-2.0, runs on kind, but six months old. Key agents on `ate.actor.uid`; watch `WorkerPool`/`ActorTemplate`. Our model must not assume agent = pod. Low lock-in; GKE-only parts are optional. |
| Kueue / Volcano | **Watch + scrape** (Kueue) / alongside | Queueing time for agent jobs; a stall reason. |
| ToolHive, kmcp, MCP Registry, agentregistry | **Watch** (CRs) / enrichment | Tool entities, tool catalog metadata. |
| Kagenti | **Alongside** | SPIFFE IDs are a good agent identity key; adopt them if present. |
| A2A (AAIF) | **Ingest** | Hand-off edges. |
| NVIDIA Dynamo/Grove, KAITO, HAMi, OpenShell | **Alongside** | Scrape if present; HAMi fractions affect attribution; OpenShell policy decisions are a later audit source. |
| Kubeflow (Graduated) | **Alongside, later** | KFP runs as workflow trees and TrainJob GPU cost. A natural integration, but it is upstream work; later. |
| k8s DRA / workload-aware scheduling | **Watch** | `ResourceClaim` gives the GPU↔pod binding where exporters lack it. |

## 13. Kubernetes-native design

### 13.1 Helm chart

**Ships today** (`deploy/helm/swarmwatch`, the small tier):

- One `StatefulSet` with `replicas: 1` (one writer on one SQLite file) and a
  `ReadWriteOnce` PVC from `volumeClaimTemplates`. The single binary runs the
  OTLP receiver, scraper, assembler, cost engine, alerting, API and UI.
- Two ClusterIP Services: OTLP (`service.type` may make it a LoadBalancer or
  NodePort, only with TLS) and the login-less API/UI, which is always
  ClusterIP.
- A restricted pod (non-root, read-only root, no capabilities, seccomp
  `RuntimeDefault`, no service-account token), startup/readiness/liveness
  probes, and a `NetworkPolicy`: OTLP and the API from the release namespace
  (plus listed namespaces), egress to kube-dns only plus listed peers.
- Ingest tokens, the salt and OTLP TLS come from existing Secrets mounted as
  files; tokens are hot-reloaded.
- Optional `ServiceMonitor` and `PrometheusRule` for swarmwatch's own
  `/metrics`; optional in-process backups to a second PVC with an optional
  off-cluster copy job (docs/adr/0006-resilience.md); a `helm test` ingest
  check.
- No HA in this tier: resilience is fast restart, no data loss on crash,
  backups and safe upgrades (docs/adr/0006-resilience.md).

**Planned** (cluster tier, phases 3 and 4; not in the chart yet):

- A `swarmwatch-collector` gateway Deployment (HPA on queue length) in
  front of a separate `swarmwatch-server` Deployment.
- An optional `swarmwatch-node` DaemonSet: per-node hostmetrics, GPU
  exporter scrape, a local OTLP endpoint for node-local agents.
- ClickHouse via an external URL (`storage.backend: clickhouse` is reserved
  and fails to render today), or a subchart for evaluation only.
- Provisioned Grafana dashboards (they exist under `deploy/grafana`, not in
  the chart), and RBAC with read-only watches on the CRDs we know.
- Values toggling each integration: opencost, dcgm, amd, agentSandbox,
  kagent, substrate, inferencePool, kueue.
- CRD discovery is **dynamic**. We use the discovery API with graceful
  absence, because groups and versions churn (agent-sandbox `v1beta1`,
  ToolHive `v1beta1`, kagent `v1alpha2` → 1.0).

### 13.2 Operator and CRDs (optional, phase 4)

- **`AgentObservability`** (namespaced). It selects workloads by label or by
  CRD kind (kagent `Agent`, `Sandbox`, Substrate `ActorTemplate`) and
  declares:
  - instrumentation: it creates or links an OTel `Instrumentation` CR, and
    injects the env for CLI agents (Claude Code, Copilot, Codex, Gemini);
  - sampling;
  - content-capture policy (default off);
  - attribution labels (team, project, cost centre).
- **`SwarmPolicy`** (namespaced). It sets:
  - SLOs: stall timeout, max fan-out, max depth, error-rate thresholds;
  - alert routes.
  Spend thresholds first; budgets with chargeback later.
- **`CostModel`** (cluster-scoped). It holds:
  - price-table overrides;
  - the plan catalog;
  - energy tariffs;
  - the idle-cost policy;
  - the OpenCost endpoint.
- **Reconcile loop.**
  - Watch agent and inference CRs and build the entity graph (object UID →
    agent key).
  - Annotate workloads for injection.
  - Validate that GPU exporters carry pod labels; report a `Degraded`
    condition when attribution would be inferred-only.

### 13.3 Tenancy and scaling

- **Tenancy.** Namespace maps to team by default (label-overridable).
  Multi-cluster federation is planned.
- **Scaling.**
  - Stateless collectors scale horizontally.
  - The assembler partitions by `root_run_id` hash; consistent hashing
    across replicas uses a load-balancing exporter keyed on run id.
  - ClickHouse scales the usual ways.
- **Sampling.** Tail sampling **never drops** turn-, run- or tool-level
  summary spans or ledger inputs. It may drop verbose child spans.

## 14. Deployment modes

| Mode | Command / artifact | Components | Storage | For |
|---|---|---|---|---|
| Local | `swarmwatch serve` (single static binary, macOS/Linux/Windows) | Embedded collector, scrape, Ligus exporter, UI | SQLite | Solo |
| Home lab | Hub: `swarmwatch serve --hub`; hosts: `swarmwatch agent` (systemd/launchd/Windows service) or docker-compose | Agents buffer and forward OTLP, scrape local servers and power | Hub SQLite + user's Prometheus/VictoriaMetrics | Small team |
| Kubernetes (small tier, ships) | `helm install swarmwatch` | One StatefulSet pod (the single binary) | SQLite on a PVC | Home lab, small team |
| Kubernetes (cluster tier, planned) | `helm install swarmwatch` (+ optional operator) | Server, collector gateway, node DaemonSet | ClickHouse + Prometheus-compatible | Platform team |

## 15. Stack, licensing and publication

**Stack.** Go for the collector distro, server, agent and operator:

- the OTel Collector, `ocb`, controller-runtime, client-go and Prometheus
  libraries are all Go;
- it builds single static binaries;
- the Langstroth relay is already Go.

Rust (Ligus's language) was considered and rejected: the collector, operator
and k8s ecosystem would all need FFI or rewrites. The UI is TypeScript +
React. Storage drivers are modernc SQLite and clickhouse-go.

**License.** **Apache-2.0**.

- It matches OTel and CNCF.
- It includes a patent grant.
- It keeps a CNCF Sandbox donation possible.
- Platform teams adopt it without legal friction.

The rejected alternatives:

- **AGPL** deters the platform teams that would run it.
- **BSL, ELv2 and FSL** rule out CNCF and invite forks.

Contributions are accepted under Apache-2.0 section 5 (inbound = outbound), with no DCO sign-off or CLA (CONTRIBUTING.md).

**Publication.**

- Docs and fixtures keep generic examples (no real hosts, IPs or personal
  data); `make fixtures-check` enforces it for fixtures.
- Upstream contributions that help us (OTel GenAI proposals, scrape fixes)
  are made on their own merits.
- Images are published to ghcr on each release.

## 16. Phased plan

Each phase ends with **executable acceptance tests**. These are Go
integration tests plus golden fixtures: recorded OTLP and metrics from real
runtimes, replayed into the binary.

### Phase 0: spike (≈2 weeks)

- Record fixture telemetry from Claude Code (metrics, events, beta traces),
  Copilot CLI, Codex, Gemini CLI, llama.cpp `/metrics` and `/slots`, vLLM,
  and a Ligus event log.
- Build the collector distro skeleton.
- **Accept:**
  - fixtures replay into SQLite;
  - `genainorm` maps every fixture's spans to `invoke_agent`, `chat` or
    `execute_tool` with no unmapped root spans;
  - field inventory documented.

### Phase 1: MVP, local single binary

Scope:

- OTLP receiver;
- scrape profiles for llama.cpp, vLLM and Ollama (poller);
- Ligus exporter;
- run-graph assembler;
- turn outcomes and timings;
- cost engine: price table, Claude Code and Copilot plan windows, energy
  model from power metrics and tariff;
- UI: swarm tree and timeline, leaderboard, cost breakdown, inference health;
- Grafana dashboards;
- `swarmwatch env`;
- basic alerts (webhook, ntfy).

**Accept:**

1. Replaying a Claude Code session with two subagents yields one root run
   with two `spawn` children whose tokens and cost add up to
   `claude_code.token.usage`/`cost.usage` within 1%.
2. A Ligus fixture with a workflow (agent → gate → agent) yields stage runs, a
   `gate` edge, and a stall flagged "awaiting gate" after the policy timeout.
   `turns.by_agent_7d` and `workflows.*` match `ligus serve`'s dashboard values
   for the same log.
3. An empty agent reply is classified `empty`. A never-completed stream after
   simulated host death is `abandoned`.
4. Proposal fixture: approve, reject and request-changes are counted. Approval
   rate and revise count are correct.
5. With a llama.cpp fixture (two slots, spec decoding on), the health view
   shows busy slots, deferred requests, prompt/gen tok/s and acceptance =
   accepted/draft. A turn in a window of `requests_deferred > 0` shows queue
   time.
6. Energy: synthetic 300 W for 1 h at $0.20/kWh with a PSU efficiency of 0.9
   gives $0.0667. Two turns with a 3:1 token weight split it 3:1 (minus idle).
7. With content capture off, no stored row contains any fixture prompt string.
   A grep test runs over the DB.
8. Single binary under 80 MB, starts in under 1 s, ingests 1k spans/s on a
   laptop.

### Phase 2: distributed (home lab)

Scope:

- `swarmwatch agent` with disk buffer;
- hub mode;
- host liveness, crash and restart detection;
- exact and inferred turn → endpoint → GPU attribution;
- optional OpenAI-compatible tap;
- PromQL federation with an existing Prometheus;
- Prometheus rule export;
- multi-host Ligus (several member devices, de-duplicated).

**Accept:**

1. Kill an agent host mid-turn: within 2 heartbeats the host is offline, the
   turn is `abandoned`, the run shows a stall reason "host offline", and the
   hub raises a crash alert. A restart is counted once.
2. Two endpoints serve the same model. With the tap, 100% of turns get an
   `exact` backend. Without it, attribution is `inferred` with
   confidence < 1, and never silently wrong; a fixture with ambiguous windows
   asserts the "unknown" bucket.
3. Network partition for 10 minutes: no data loss, thanks to the agent's
   disk buffer. Late spans re-assemble the run tree identically to an
   uninterrupted run (golden comparison).
4. Federated mode issues zero scrapes and gives health values equal to
   scrape mode on the same data.

### Phase 3: Kubernetes (Helm)

Scope:

- Helm chart;
- ClickHouse backend;
- `k8sattributes`;
- DCGM and AMD scrape with pod join;
- OpenCost integration;
- dynamic CRD watch: agent-sandbox, kagent, `InferencePool`,
  `LLMInferenceService`, Kueue;
- OTel Operator documentation path for Python agents;
- vLLM/llm-d EPP profiles.

**Accept** (kind cluster in CI; GPU tests on a labelled self-hosted runner):

1. `helm install` on kind with agent-sandbox and kagent installed: a kagent
   agent run in a `Sandbox` appears as an agent entity linked to its
   `Sandbox` UID, with run tree and tokens.
2. Uninstalling kagent CRDs degrades gracefully: no crash loop, and a
   condition is reported.
3. With a mock OpenCost API and DCGM fixture, per-run GPU $ equals pod-interval
   allocation × the run's token share, and the namespace total equals
   OpenCost's namespace total within 1%.
4. Storage parity: the same fixtures on SQLite and ClickHouse give identical
   run trees and ledger totals.
5. 10k spans/s sustained with 3 collector replicas, no tree breakage
   (assembler partitioning by run id).

### Phase 4: operator, CRDs, density platforms

Scope:

- `AgentObservability`, `SwarmPolicy` and `CostModel`;
- auto-instrumentation wiring;
- Agent Substrate integration (actor time-slicing);
- agentgateway and A2A hand-off edges;
- ToolHive/kmcp tool entities.

**Accept:**

1. Applying `AgentObservability` to a namespace instruments a Python agent
   with zero code changes; its spans appear within 1 minute.
2. A Substrate actor suspended on pod A and resumed on pod B stays **one**
   agent with continuous run history, and GPU time is split at the
   suspend/resume boundary.
3. A `SwarmPolicy` fan-out violation fires once per run (de-duplicated).

### Phase 5: open-source readiness

Covers naming, the license files, the security review, the docs site and a
public demo.

**Accept:**

- clean secret and privacy scan;
- reproducible builds;
- signed images;
- install-to-first-swarm-tree in under 10 minutes on a fresh laptop.

## 17. Risks

| Risk | Likelihood | Mitigation |
|---|---|---|
| GenAI conventions churn (all Development) | High | `genainorm` with pinned schema + fixture tests per runtime version; alias layer |
| Vendors change CLI telemetry (beta traces, attribute renames, e.g. agent-sandbox metric label change in v1.0.11) | High | Golden fixtures per version in CI; tolerate unknowns; don't depend on beta-only fields for core metrics |
| Plan-limit data has no official API (Antigravity) or is client-side only (Claude status line) | High | Mark the confidence; let users enter plan data by hand; drop sources that break |
| Inferred attribution is wrong and erodes trust | Medium | Show the confidence everywhere; "unknown" bucket; push exact paths (tap, server spans) |
| Run-graph inference across hand-offs yields false edges | Medium | Evidence levels; dashed edges; never merge runs on inference alone |
| Scope creep into evals or gateways | Medium | Non-goals; export to Langfuse/Phoenix |
| Young k8s projects (Substrate, kagent 1.0, OpenShell) churn or die | Medium | Dynamic discovery; integrations as plugins; build on graduated or incubating projects only |
| Content leakage via misconfigured sources | Medium | Redact processor is non-optional; grep test in CI; content in a separate table |
| Maintainer bandwidth | High | Phase gates; MVP is deliberately one binary |

## 18. Open questions

> **Resolved 2026-11-13:** Q1 the name stays "swarmwatch". Q2
> Apache-2.0 (LICENSE added). Q3 first integrations: Claude Code, Copilot CLI, Ligus, llama.cpp,
> vLLM. Q10 idle GPU energy stays in a separate bucket (spreading optional).
> The rest remain open.

1. **Name.** Keep "swarmwatch"?
2. **License.** Confirm Apache-2.0.
3. **First integrations.** Proposed order: Claude Code, Copilot CLI, Ligus,
   llama.cpp, vLLM, then Codex and Gemini. Is Ollama early enough given it
   has no `/metrics`?
4. **Plan windows.** Is a Claude Code status-line forwarder acceptable as the
   first plan-limit source, and Copilot's billing API with a token?
5. **Ligus.** Do we add native `gen_ai.*` emission to Ligus, so the join is
   exact? That is a Ligus change.
6. **Agent Substrate.** Experimental in phase 4, or earlier?
7. **Kubeflow.** Integrate KFP run trees before or after 1.0?
8. **Multi-tenant store.** Plan it from day one (ClickHouse with a tenant
   column already supports it), or add it later?
9. **Grafana plugin.** Ship one, or only provisioned dashboards plus our UI?
10. **Energy defaults.** Should idle power go to an "idle" bucket (default) or
    be spread across agents?

## Sources

The key sources are linked inline. The main ones:

- OTel GenAI conventions:
  - [semantic-conventions-genai](https://github.com/open-telemetry/semantic-conventions-genai)
  - [Dash0 explainer (Sep 2026)](https://www.dash0.com/knowledge/opentelemetry-genai-semantic-conventions-explained)
- Agent CLI telemetry:
  - [Claude Code monitoring](https://code.claude.com/docs/en/monitoring-usage) and [status line](https://code.claude.com/docs/en/statusline)
  - [Copilot OTel reference](https://docs.github.com/en/copilot/reference/enterprise-administrators/opentelemetry-reference)
  - [Gemini CLI telemetry](https://github.com/google-gemini/gemini-cli/blob/main/docs/cli/telemetry.md)
  - [Codex rate limits](https://github.com/openai/codex/blob/main/codex-rs/codex-api/src/rate_limits.rs)
- Inference servers and gateways:
  - [vLLM metrics](https://docs.vllm.ai/en/latest/design/metrics.html)
  - [llama.cpp server](https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md)
  - [Ollama metrics PR](https://github.com/ollama/ollama/pull/18508)
  - [LiteLLM prices](https://github.com/BerriAI/litellm/blob/main/model_prices_and_context_window.json)
- Cost and GPU:
  - [OpenCost inference cost](https://www.cncf.io/blog/2026/08/05/opencost-1-121-0-first-of-a-kind-kubernetes-inference-cost-tracking/)
  - [DCGM exporter](https://github.com/NVIDIA/dcgm-exporter)
  - [AMD metrics exporter](https://instinct.docs.amd.com/projects/device-metrics-exporter/en/main/configuration/metricslist.html)
- Agent platforms on Kubernetes:
  - [agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox)
  - [Agent Substrate](https://github.com/agent-substrate/substrate)
  - [kagent](https://github.com/kagent-dev/kagent)
  - [Inference Extension metrics](https://gateway-api-inference-extension.sigs.k8s.io/guides/metrics-and-observability/)
- KubeCon NA 2026:
  - [CNCF KubeCon NA 2026 release](https://www.cncf.io/announcements/2026/11/10/cncf-hits-major-milestones-with-global-community-growth-record-industry-investment-and-a-new-generation-of-projects-to-build-ai-systems-in-production/)
