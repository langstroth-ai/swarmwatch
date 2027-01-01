# Phase-0 spike findings (2026-11-13)

> **Historical.** Phase-0 spike notes from November 2026, kept for reference. The design that followed is in [DESIGN.md](../DESIGN.md).

Short version of what the spike learned. Details: the
[field inventory](telemetry-inventory.md), the
[Ligus exporter sketch](ligus-exporter.md) and ADRs
[0001](../adr/0001-otlp-ingest-without-full-collector.md)–[0004](../adr/0004-sqlite-schema-v0.md).

## Phase-0 acceptance (DESIGN.md §16)

| Criterion | Result | Where |
|---|---|---|
| Fixtures replay into SQLite | pass (Claude Code ×2, Copilot CLI) | `internal/pipeline` `TestReplayFixturesIntoSQLite` |
| `genainorm` maps every fixture span to `invoke_agent`/`chat`/`execute_tool`, no unmapped roots | pass | `internal/normalize` `TestFixturesHaveNoUnmappedRoots` |
| Field inventory documented | done | `telemetry-inventory.md` |
| Collector distro skeleton | **replaced** by own pdata receiver (ADR 0001) | `internal/ingest` |

Not captured yet: Codex, Gemini CLI, vLLM, a real Ligus log (synthetic
fixture instead) — see PLAN.md.

## What we learned

1. **Subagent trees are recoverable from both CLIs.**
   - Claude Code with beta traces: subagent spans nest under the main
     agent's `Agent` tool → `tool.execution` span and carry `agent_id`. Exact
     (`trace`) edges. Background subagents nest the same way; their
     completion shows up as a second interaction of the main agent.
   - Claude Code without traces: events still carry `agent_id`, `prompt.id`,
     `session.id` (and span ids). The same tree comes out with `inferred`
     edges. `parent_agent_id` is absent for first-level subagents.
   - Copilot CLI: `execute_tool task` → `invoke_agent <name>` nesting. Exact
     edges. Async completion arrives as a new trace with an `agent_idle`
     span event whose agent id is not on the subagent's spans.
2. **Token semantics differ.** Claude Code's `input_tokens` excludes cache;
   GenAI-convention `gen_ai.usage.input_tokens` (Copilot) includes cache
   reads and writes. The normaliser stores the uncached remainder.
3. **Don't double count.** Claude Code emits each model call as a span and
   an `api_request` event (same `request_id`); Copilot's `invoke_agent`
   spans repeat their chats' usage. Count calls once. With that rule the
   assembled run tree's tokens and cost equal Claude Code's own
   `token.usage` / `cost.usage` metrics (acceptance 1).
4. **Copilot AI credits = Σ chat-span `nano_aiu` / 1e9** (3.33 in the
   capture, matching the CLI's own summary). Copilot's token metrics use
   `gen_ai.client.inference.usage.*` names, not semconv
   `gen_ai.client.token.usage`.
5. **Identity is on every Claude Code record** (email, account ids, org
   id); content is redacted at the source by default. Redaction is
   mandatory in our pipeline and tested with a DB grep.
6. **llama.cpp** exposes everything the health view needs except KV usage;
   context pressure comes from `/slots`. Spec-decode acceptance on the lab's
   worker: 116/1458 ≈ 8% (n-gram drafting) — a useful real alert case.
7. **Ligus** stores envelopes decrypted in a WAL SQLite DB; an exporter can
   tail it read-only by `row_id`. It has no tokens, no per-node workflow
   timestamps and no liveness in the log (presence moved to the relay).
8. **Binary budget.** Own receiver + store + UI: 18.6 MB, ~40 ms to ready.
   The Collector with `prometheusreceiver` alone would be 101 MB.
9. **Ingest throughput:** ~6.3k spans/s end to end (normalise, redact,
   SQLite on disk, session re-assembly) on an M4 for small sessions.

## Open issues found

- Session recompute is O(session) per batch — debounce before long sessions
  (WS2).
- ~~`organization.id` is kept as-is; decide keep/hash/drop (WS1).~~
  Decided: keyed hash into a billing account at ingest
  ([ADR 0005](../adr/0005-billing-accounts.md)).
- No `api_error`/`api_refusal`, `parent_agent_id` (nested), plan-window or
  `session.shutdown` fixtures yet — need targeted captures (WS1/WS3).
