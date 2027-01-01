# ADR 0003: Run-graph assembly by session recompute, with edge evidence levels

- Status: accepted (phase 0; cross-session edges are WS2)

## Context

DESIGN.md §5.2 defines runs (one agent working on one task) and typed edges
with `evidence` and `confidence`. The spike captured real data to see how
parent/subagent relationships actually appear:

- **Claude Code 2.1.312, traces on** (`CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`):
  one trace per interaction. The main agent's `claude_code.tool`
  (`tool_name=Agent`) span has a `claude_code.tool.execution` child, and the
  subagent's `llm_request` / `tool` spans nest **under that execution span**.
  Subagent spans carry `agent_id`; their `gen_ai.conversation.id` is the
  agent id, not the session id. Top-level subagents carry **no
  `parent_agent_id`** (it appears only for nested subagents). Background
  subagents (`run_in_background`) nest the same way inside the first trace;
  their completion arrives as a **second interaction** (new trace, new
  `prompt.id`) of the main agent.
- **Claude Code, traces off** (default): `api_request`, `tool_result`,
  `subagent_completed` events still carry `agent_id`, `session.id`,
  `prompt.id`, and — because logs are exported with trace context — even a
  `spanId` that points at the Agent tool's execution span. Metrics carry
  `query_source=main|subagent` and `agent.name` but no agent id.
- **Copilot CLI 1.0.106**: plain GenAI spans. A subagent is
  `execute_tool task` (`gen_ai.transfer.target.name=explore`) →
  `invoke_agent explore` → `chat`. The subagent's async completion produces
  a second trace whose root `invoke_agent` carries a
  `github.copilot.system.notification` span event (`agent_idle`,
  `agent_id`, `agent_type`), but that agent id appears nowhere on the
  subagent's own spans.

So subagent trees **are recoverable** for both runtimes: exactly via span
nesting when traces are on, and approximately from events alone.

## Decision

**Assembly unit and algorithm.** The unit is a session (`runtime` +
`session.id`/`gen_ai.conversation.id`). On every ingest batch the pipeline
re-reads all spans and events of each touched session and runs a pure
function `rungraph.Assemble(spans, events)`, then atomically replaces that
session's runs and edges. Run ids are hashes of stable keys
(`runtime|session|main`, `…|agent|<agent_id>`, `…|span|<trace/span>` for
nested `invoke_agent` spans without an agent id). This makes assembly
idempotent and order-independent by construction (tested by shuffling the
fixture 20 times), and late data simply triggers a recompute.

**Span ownership.** A span belongs to the nearest ancestor-or-self that
defines an agent instance: a span with an agent id, or a nested
`invoke_agent` span. Everything else belongs to the session's main run.
Events join their agent id's run, else the run of the span they reference,
else the main run.

**Edge evidence, strongest first:**

| Evidence | Confidence | Signal |
|---|---|---|
| `trace` | 1.0 | the parent span of a run's earliest span is owned by another run |
| `explicit` | 1.0 | the runtime stamped `parent_agent_id` (or `swarmwatch.run.parent_id`) and that parent run exists |
| `inferred` | 0.7 | a subagent seen in a session with no parent evidence is attributed to the session's main agent (wrong for nested subagents, hence < 1) |

The strongest available evidence wins; edges record a human-readable
`reason`. Inferred edges render dashed in the UI. Runs are never merged on
inference.

**Usage accounting.** A model call is counted once: spans and events with
the same `request_id` merge (Claude Code emits both); the event's
`cost_usd` wins because only it carries the runtime's estimate. Copilot's
`invoke_agent` spans repeat their children's usage and `nano_aiu` as
aggregates, so usage is read from `chat` spans only.

**Turns.** One `invoke_agent` span = one turn; with traces off, distinct
`prompt.id`s of the main agent; a completed subagent has at least one turn.

## Consequences

- Phase-1 acceptance 1 passes on the real fixture: one root, two `spawn`
  children (trace evidence), tokens and cost equal to
  `claude_code.token.usage` / `cost.usage` within 1%.
- With traces off, the same tree appears with `inferred` edges.
- Cost: recompute is O(session) per batch, so very long sessions get slower
  ingest (bench: ~6k spans/s for small sessions). WS2 adds debounced
  assembly (coalesce sessions per tick) before this matters.
- Cross-session edges (Ligus hand-offs, workflow stages, `TRACEPARENT`
  propagated into child CLIs — Claude Code's interaction span records
  `parent.source`) need a second pass over runs, not spans; that is WS2.
- Copilot's `agent_idle` notification could become an explicit
  "subagent result delivered" signal if Copilot ever puts the agent id on the
  subagent's `invoke_agent` span; today we would have to match by
  `agent_type` + time, so we don't.
