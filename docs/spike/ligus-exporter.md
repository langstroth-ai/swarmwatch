# Ligus exporter sketch (phase-0 spike)

> **Superseded.** This sketch read the Ligus event database directly. That
> reader and its `testdata/hive` fixtures were removed: `swarmwatch ligus`
> now reads only the content-free `ligus facts export --jsonl` stream and
> never opens the Ligus database (PLAN.md WS5, DESIGN.md §6.3). Kept for
> the design history.

> Ligus is short for *ligustica*. The exporter package is `internal/ligus`.

How swarmwatch reads Ligus turns, proposals and workflows. Grounded in a
read-only review of the public Ligus repo (file references are to that repo)
and implemented as groundwork in `internal/ligus` (wire types, vote folding,
read-only tailing reader, synthetic fixture). The mapping itself is WS5 in
[PLAN.md](../PLAN.md). Ligus is never modified.

## Where the data is

- **Event log:** SQLite `hive.db`, WAL mode.
  - Headless CLI / `ligus serve`: `$LIGUS_DATA_DIR/hive.db`, default
    `~/.ligus/hive.db`.
  - Desktop: the app-data dir of the desktop identifier `ai.ligus.desktop`
    (`~/Library/Application Support/ai.ligus.desktop/hive.db` on macOS).
- **Table** `events(row_id INTEGER PK AUTOINCREMENT, event_id UNIQUE,
  session_id, workspace_id, sequence, kind, scope, timestamp, envelope_json)`.
  Rows are inserted and sometimes deleted (chunk pruning after a message
  completes, chat deletion, workspace purge), **never updated**. Tail with
  `row_id > cursor`, as Ligus's own `envelopes_after_row` does.
- **Envelopes are stored decrypted** locally; E2EE applies on the relay wire
  only. A member device can therefore read them with no key handling, and
  the exporter adds nothing to the relay — Ligus's E2EE model is unchanged.
- **Alternative:** `ligus serve` has a bearer-token HTTP API
  (`/v1/chats`, `/v1/chats/:id/messages`, `/v1/proposals`, `/v1/hosts`,
  `/v1/dashboard`, SSE `/v1/events` with a 1024-event replay ring). It
  carries projection diffs, not envelopes, and no workflow or host events.
  Use it only where reading the DB is impossible (e.g. remote box).

**Decision for WS5:** read the DB directly, read-only (`mode=ro`), cursor
persisted in swarmwatch's own store. Fall back to the `ligus serve` API as
a second source later.

## JSON shape (what `internal/ligus` decodes)

- Envelope fields are camelCase: `id, eventId, sessionId, workspaceId,
  sequence, lamport, timestamp, actorStamp, payload, scope, signerDeviceId,
  signature`. Canonical order is `(lamport, eventId)`.
- `payload` is tagged by **`"kind"`** with camelCase variant names, but the
  **variant fields are snake_case** (`message_id`, `trigger_id`,
  `proposal_id`); embedded structs (`ChatMessage`, `ActionProposal`,
  `WorkflowRun`) are camelCase again.
- Workspace config (agents, hosts) lives in its own session whose id is a
  UUIDv5 of the workspace id.
- `sessionSnapshot` rows are periodic projections: skip them.

## Mapping (event → swarmwatch)

| Ligus | swarmwatch |
|---|---|
| user `messageAppended` (role `user`) | trigger; queue starts |
| `turnClaimed {trigger_id, device_id}` | queue ends; host placement (`device_id`) |
| agent `messageAppended` (`responderId`, `replyToMessageId`, `runtimeId`, `originDeviceId`) | **turn** of the run keyed `hive|chat|agent=<responderId>`; start time |
| first `messageChunkReceived` | `start_ms` (chunks flush every ~750 ms, so this is coarse) |
| `messageCompleted {body}` | end; outcome `empty` if body is blank and no tool calls, else `success`; only `len(body)` is exported |
| no `messageCompleted` and host offline / stale > policy | `abandoned` |
| `messageRemoved` then a new reply to the same trigger | `retry` edge |
| reply whose `replyToMessageId` was authored by another agent | `handoff` edge, evidence `explicit` |
| `toolCalls[]` on the message | tool calls (name, server; no inputs) |
| `proposalUpserted` / `proposalVoteCast` / `proposalRefined{requestChanges}` / `proposalDismissed` | proposal events; status re-folded with `hive.FoldStatus` because an upsert's status can be stale; `requestChanges=true` counts as a revise |
| `workflowRunUpserted` (full snapshot each transition) | workflow run (`invoke_workflow`), one stage run per node, `stage` edges from `dependsOn`, `gate` edge for gate nodes with `proposalId`; stall "awaiting gate" while a node is `awaitingApproval` past policy |
| `workspaceHostUpserted` | host entity (kind device/worker). **Not liveness**: live presence moved to relay presence slots (30 s beat, 90 s timeout) that are not in the log; liveness comes from `swarmwatch agent` heartbeats or `hive serve /v1/hosts` |
| `agentUpserted` / `agentRosterUpdated` | agent entities (pseudonymous id and label, runtime, pseudonymous host binding; the name is dropped) |

**Timing caveats.** ChatMessage has no completed-at field; a turn's end is
the envelope `timestamp` of `messageCompleted`. Workflow nodes have no
timestamps; stage durations come from the envelope timestamps of successive
`workflowRunUpserted` snapshots in which the node's status changed.

**Gap: no tokens.** Ligus records no token usage or model-call timings (its
`dashboard_hive.rs` says "no cost metric"). The exporter joins each Ligus
turn to the runtime's own OTel (e.g. Claude Code spans from the agent's
host) by agent runtime + host + time window, marked `inferred`. Follow-up
for Ligus itself (the maintainers' call, DESIGN.md §18 Q5): emit `gen_ai.*` spans
natively and pass `TRACEPARENT`/`SWARMWATCH_RUN_ID` into the runtimes it
launches, making the join exact.

## Dashboard parity (acceptance 2)

`ligus serve`'s dashboard (`crates/hive-cli/src/serve/dashboard_hive.rs`)
must agree with swarmwatch views over the same log:

| Ligus metric | Definition to replicate |
|---|---|
| `turns.today` / `turns.7d` | messages with role `assistant` or `agent` and `kind == message`, `createdAt` in window |
| `turns.by_agent_7d` | same, keyed by `msg.author` (display name); swarmwatch keys by the responder's pseudonym label instead (`agent-<6 hex>`, `primary`), since it stores no names (DESIGN.md §11): counts agree per agent, keys differ |
| `workflows.running` / `.awaiting_approval` | run status `running` / `awaitingGate` |
| `workflows.failed_today` / `.completed_today` | status `failed` / `completed` with `updatedAt` ≥ local midnight |
| `proposals.open` | status `open`, not dismissed, not superseded |
| `agents.busy` | responders of streaming messages < 600 s old among the last 20 messages per chat |

Note `turns.*` counts messages by `createdAt`, not completed turns, and keys
by display name; parity tests must use the same definitions (with labels in
place of names; two agents sharing a display name, or primaries with
different names, are counted apart and together respectively).

## Fixture

`testdata/hive/workflow-gate-synthetic.jsonl` is hand-built from the serde
shapes (real workspaces hold private content): user prompt → workflow
`draft` (agent) → `review` (gate, request-changes then approve) → `ship`
(agent, **empty** completed body). It exercises stage runs, the gate edge,
the revise count, the vote fold and the `empty` outcome.

## Implementation (WS5)

`internal/ligus` now maps the log (`mapper.go`), folds proposals in canonical
order exactly as Ligus's projection does (`fold.go`: upsert replaces, per-actor
last vote wins, role floor, no self-approval, 0 required never approves),
computes `ligus serve`'s log-derived dashboard metrics with the same
definitions (`dashboard.go`), flags gates awaiting approval past policy
(`stall.go`), joins turns to runtime OTel by time window (`join.go`,
`inferred`), and tails with a persisted checkpoint (`exporter.go`;
`swarmwatch ligus`). Entity rows live in migration `0501_ligus.sql` behind
`store.LigusStore`; spans and events go through the pipeline with
`runtime=ligus`. A second synthetic fixture,
`testdata/hive/workspace-synthetic.jsonl`, covers turns (claim, chunks, tool
calls, handoff, retry, abandoned stream, non-streaming reply, archived chat),
eight proposals (approve, reject, request changes with a replayed note,
supersede, quorum of two, dismiss, self-approval, a vote read before its
upsert, a sub-floor reject, applied) and a failed workflow. Its bodies carry a
canary string that a DB-wide grep test checks never reaches the store.

Records use the run graph's vocabulary (`internal/rungraph/attrs.go`,
mirrored in `internal/ligus/vocab.go`): turn lifecycle events
(`swarmwatch.turn.triggered|claimed|first_output|completed|removed`) keyed by
`swarmwatch.turn.id` = the Ligus message id, with trigger id/kind and output
id so hand-offs resolve as `msg:` links; stage records carry run, stage,
kind, `depends_on`, normalised status and proposal id
(`swarmwatch.workflow.stage` events); workflow records carry run id and
status. `ligus_turns.span_id` maps a message id to its turn span id for joins
keyed by span (e.g. cost-ledger rows). The abandoned sweep runs only once the
exporter has caught up with the log.

Known limits: workflow and stage spans are `invoke_workflow`, so the current
assembler leaves those runs `open` (WS2 hook); a turn completed after it was
swept as abandoned corrects its row but not the already-written span;
`agents.online`, `hosts` and `proposals.awaiting_me` need live presence or a
viewer identity and are not derived from the log.
