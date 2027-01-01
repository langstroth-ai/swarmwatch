# Colony attribute contracts (WS9, bee-inspired features)

Status: 2026-11-13 (Ligus 2.1 mapping: see the last section). What a source (Ligus 2.1 first; any SDK, `swarmwatch
wrap` or runtime may emit the same) stamps so swarmwatch's colony views
(`internal/colony`, `/api/v1/colony/*`) can compute the bee-inspired [sw]
features of [../brand/bee-inspired-design.md](../brand/bee-inspired-design.md).
Every view degrades to "no data" without them; nothing here is required
for the existing run graph.

Rules that apply to every contract below:

- **No content.** Values are ids, enums, counts, durations and opaque
  keys. Never message, prompt, proposal or diff text, never a path or repo
  name in clear (redaction drops `file.path` and friends anyway).
- **No raw identities** (DESIGN.md §11, maintainer decision O4). Device, host,
  agent and member ids, lease holders and agent names identify devices,
  agents and the people behind them. A source may send them; swarmwatch
  stores only opaque keyed ids. For Ligus the exporter replaces each with
  its pseudonym (`UUIDv8(HMAC(install key, "ligus|id|" + raw))`) before
  anything is folded, so every attribute below that holds such an id holds
  the pseudonym, consistently across events, spans, rows and views; and an
  "agent name" is the agent's label (`agent-<6 hex>` from the pseudonym,
  `primary` for a chat's primary runtime), never its display name. A
  source other than Ligus sending an agent name keeps its own policy
  (`agent.name` is not a person); people are never named.
- **swarmwatch observes.** These attributes describe what happened; none
  is read back by a router through swarmwatch except published scores.
- Attributes ride on the event or span named; resource attributes work too.

## Task class (dance floor, §2; E2)

| Attribute | On | Value |
|---|---|---|
| `swarmwatch.task.class` | turn lifecycle events (`swarmwatch.turn.triggered|claimed|completed`, keyed by `swarmwatch.turn.id`), or any span/event of the run | short class name, e.g. `triage`, `refactor`, `docs`, `review` |
| `swarmwatch.task.class` | `swarmwatch.proposal.created` (with `swarmwatch.proposal.id`) | class of the proposed work |

Lookup order: the turn's own events, then the run, then `any`. The class is
a label for grouping, not a quality claim, so it may come from the agent or
the router; the score itself is computed only from measured outcomes.

## Roles (role mix, §6)

| Attribute | On | Value |
|---|---|---|
| `swarmwatch.agent.role` | turn lifecycle events (with `swarmwatch.turn.id`) | `proposer`, `reviewer`, `tool_runner`, `stage`, or another short role name |
| `swarmwatch.proposal.voter_agent` | `swarmwatch.proposal.voted` | the voting **agent's** name as runs carry it (`agent.name`; for Ligus, the pseudonym label `agent-<6 hex>`, never a display name). Omit for votes by people: swarmwatch counts those as colony review activity without naming anyone |

Without the role attribute swarmwatch infers: workflow stage → `stage`,
Ligus message kind `proposal` → `proposer`, tool calls → `tool_runner`,
else `conversation`. Reviewing is only visible through the contract (or
votes), so Ligus 2.1 should stamp `reviewer` on turns that review a
proposal or another agent's output.

## Workspace touches (inferred stigmergic edges, §8; drift, §11)

Event `swarmwatch.workspace.touch`, one per file a turn changes (Ligus 2.1:
one per changed file when a proposal is applied, attributed to the
producing turn; runtimes: on each successful write/edit tool call).

| Attribute | Value |
|---|---|
| `swarmwatch.turn.id` | the turn that made the change (else the event's run is used) |
| `swarmwatch.file.key` | opaque key of the file: an HMAC of the workspace-relative path under a workspace secret. **Never the path.** swarmwatch re-keys it with its install salt at ingest regardless, so a raw path sent by mistake is not stored |
| `swarmwatch.repo.key` | opaque key of the repository/worktree, same rules |
| `swarmwatch.touch.kind` | `edit`, `create` or `delete` (optional) |

An inferred `stigmergy` edge (evidence `inferred`) joins run A to run B when
B's agent changes a file within 30 minutes (configurable) of A's agent and
the graph has no edge between the two runs.

## Coordinator heartbeat (queenright and dilution, §9)

The lease holder for a scope (the device that owns a workflow run, the
workspace's primary coordinator, a serve box, a future k8s controller)
emits a heartbeat each renewal; each member that receives it reports the
receipt.

`swarmwatch.coordinator.heartbeat`:

| Attribute | Value |
|---|---|
| `swarmwatch.coordinator.scope` | `workspace` or `workflow_run` |
| `swarmwatch.coordinator.scope_id` | workspace id or workflow run id |
| `swarmwatch.coordinator.holder` | host/device id of the lease holder (never a person); stored as a keyed pseudonym |
| `swarmwatch.coordinator.lease_ms` | lease length; the scope is lapsed when no beat arrives within it |
| `swarmwatch.coordinator.epoch` | lease epoch (fencing token); two holders on one epoch = split brain |
| `swarmwatch.coordinator.beat` | heartbeat sequence number, unique per scope |

`swarmwatch.coordinator.received`: the same `scope`, `scope_id` and `beat`,
plus `swarmwatch.coordinator.member` (the agent or host that got it; a
keyed pseudonym).

Without heartbeats (Ligus before 2.1) swarmwatch reports `active`/`quiet`
from turn completions and workflow updates, and lease alerts stay idle.

## Guard decisions (guard view, §11)

Event `swarmwatch.guard.decision`, one per boundary decision (Ligus 2.1:
device join approvals/denials, authz-on-ingest results for sync events,
worker MCP role gate and blocked tool calls, egress blocks):

| Attribute | Value |
|---|---|
| `swarmwatch.guard.gate` | `device_join`, `sync_event`, `tool_call`, `mcp_tool`, `egress` |
| `swarmwatch.guard.verdict` | `accept` or `reject` |
| `swarmwatch.guard.subject` | `nestmate` (a current member, enrolled device or approved tool: rejecting it is a false reject), `stranger`, or `unknown` |
| `swarmwatch.guard.source` | where the subject came from: device id (stored as its keyed pseudonym), MCP server name, `relay` |
| `swarmwatch.guard.reason` | short code, e.g. `not_in_roster`, `bad_signature`, `role_floor` |

Event `swarmwatch.tools.selected` (DESIGN.md §5.4) with
`swarmwatch.tool.server`, `swarmwatch.tools.offered`,
`swarmwatch.tools.dropped_cap` and `swarmwatch.tools.dropped_collision`
(counts): dropped tools count as nestmate rejects at the `mcp_tool` gate.
Accepts may be sampled; the false-reject rate is only as good as the
accept count, so emit at least the nestmate accepts.

## Experiment arms (efficiency by binding constraint, §15; E2, E5)

| Attribute | On | Value |
|---|---|---|
| `swarmwatch.experiment.arm` | any span or event of a run (`swarmwatch wrap` resource attribute, or the Ligus turn events) | arm label, e.g. `small-turns`, `batched`, `shadow`, `routed` |

The efficiency view splits rows by arm (per billing model), so E5 compares
"many small turns" with "fewer batched turns" per window-% and per $.
Useful work is read from what the system measures: approved/applied
proposals, succeeded agent stages, and line counts of applied proposals.

## Proposal sets (decision telemetry, §1; E1) — Ligus 2.1

A proposal set is several alternative proposals answering one question.
Events (all with `swarmwatch.proposal.set_id`):

| Event | Extra attributes | When |
|---|---|---|
| `swarmwatch.proposal_set.opened` | `swarmwatch.proposal_set.quorum_k` (agent quorum) | the set is created |
| `swarmwatch.proposal.created` | `swarmwatch.proposal.id` | each alternative (existing event, plus the set id) |
| `swarmwatch.proposal_set.quorum` | `swarmwatch.proposal.id` | an alternative reached the agent quorum ("piping") |
| `swarmwatch.proposal_set.stopped` | `swarmwatch.proposal.id`, `swarmwatch.proposal_set.stopped_by` (the proposal whose support stopped it, if any) | a stop signal / cross-inhibition withdrew an alternative |
| `swarmwatch.proposal_set.decided` | `swarmwatch.proposal_set.winner` (proposal id; empty = none chosen) | the human's final call |
| `swarmwatch.proposal.reverted` | `swarmwatch.proposal.id` | a decided change was reverted (or a WS7 `revert` outcome) |

Assessment scores and votes stay in the existing proposal events; no
proposal text, rationale or diff is ever sent. swarmwatch draws the set as a
node with `alternative` edges to each proposal's run and `stop` edges.

## Hygiene (hygiene panel, §12)

The workspace envelope (Ligus 2.1 sandbox, redaction, egress policy) reports
what it caught; no content, only the class and a count.

| Event | Attributes |
|---|---|
| `swarmwatch.hygiene` | `swarmwatch.hygiene.kind` (`redaction`, `injection_detected`, `egress_blocked`, `secret_in_diff`, `envelope_tightened`), optional `swarmwatch.hygiene.count`, `ligus.workspace_id` or `swarmwatch.workspace.id` |
| `swarmwatch.worktree.state` | `swarmwatch.worktree.state` (`active`, `stale`, `abandoned`, `removed`), workspace id, optional `swarmwatch.repo.key` |

swarmwatch adds stale open proposals (Ligus rows) and abandoned turns (stall
evaluator) itself. Its own redaction (content attributes dropped at ingest)
is not counted yet: follow-up.

## Progress units (marginal value per run, §15)

Event `swarmwatch.progress` on a run's session (Ligus 2.1 patch-leaving
rule, `swarmwatch wrap`, a CI hook): `swarmwatch.progress.units` (a positive
number, e.g. tests newly passing) and optionally `swarmwatch.progress.kind`
(`tests_passing`, `diff_converged`). Accepted proposals and succeeded stages
count as one unit each without any contract.

## Routing decisions (exploration report, §5; E2)

A router (Ligus 2.1 waggle-weighted routing, in shadow mode first) emits
`swarmwatch.route.decision` per routed turn:

| Attribute | Value |
|---|---|
| `swarmwatch.turn.id` | the turn that ran |
| `swarmwatch.route.task_class` | task class (as `swarmwatch.task.class`) |
| `swarmwatch.route.chosen` | agent the turn went to (falls back to the turn's agent) |
| `swarmwatch.route.preferred` | the incumbent: highest dance score at decision time |
| `swarmwatch.route.explore` | `true` when the router deliberately chose off the incumbent (the ε share) |
| `swarmwatch.route.mode` | `live` or `shadow` |
| `swarmwatch.route.shadow_choice` | shadow mode: the agent the router would have picked |

Outcomes come from the turn, never from the router or the agent. E2's cost
side (dollars and window-% per accepted proposal) is the efficiency view
split by `swarmwatch.experiment.arm` (`shadow` vs `routed`).

## Context parcels (hand-off efficiency, §7)

`swarmwatch.handoff.parcel` = `true` on the lifecycle events of the turn that
hands off with a context parcel (or of the receiving turn). Only the flag:
the parcel's content never leaves Ligus. swarmwatch compares the receivers'
first turns (tokens, tool calls, duration) with and without one.

## Ligus 2.1 mapping (WS10)

`swarmwatch ligus` maps Ligus 2.1's proposal sets, flow records and guards
onto the contracts above (`internal/ligus/mapper21.go`, `signals.go`).
Shapes are the Rust serde definitions on `feat/bee-proposal-sets`,
`feat/bee-flow` and `feat/bee-guards` (variant fields snake_case, embedded
structs camelCase, flow records tagged by `type`, guard signals tagged by
`kind` with camelCase fields); the original fixtures
were round-tripped through the Ligus core crate's own types (the reader
now consumes the facts export; its fixtures are `testdata/ligus/`). The Go mirrors declare
only id, enum, number and timestamp fields, so free text is never decoded.

Two sources: the synced event log (`events`) and the device-local
`guard_signals` table, which the exporter tails read-only by `row_id` with
its own cursor (kept in the checkpoint state next to the event cursor;
reset when the table is recreated). Signals are never synced, so an
exporter sees only its own device's signals.

| Ligus | Contract |
|---|---|
| `proposalSetOpened.set{id, agentQuorum, taskClass, producingAgentId, alternatives, scoutingDeadline, createdAt}` | `swarmwatch.proposal_set.opened`: `proposal.set_id`, `proposal_set.quorum_k`, `task.class`; on the producing agent's run; plus `ligus.proposal_set.{quality_bar, decay_per_round, required_approvals, approval_role_floor, alternatives, scouting_window_ms}` |
| `proposalUpserted.proposal{setId, taskClass}` | `swarmwatch.proposal.created` (and every proposal event) gains `proposal.set_id`, `task.class` |
| `proposalSetAlternativeAdded{set_id, proposal_id}` | set membership; a proposal whose `created` went out without a set id (older peer's upsert) gets a second `proposal.created` with it, at the same time |
| `scoutAssessmentPosted{set_id, assessment{proposalId, scoutAgentId, scoutName, scoutRuntime, score, round, attempt}}` | `swarmwatch.proposal.voted`: `proposal.voter_agent` (the scout's label from its pseudonymous agent id, `primary` for the primary runtime; `scoutName` is not read), `proposal.score`, `proposal.vote` (`score >= qualityBar`), `ligus.runtime_id`, `ligus.vote.kind=scout`, `ligus.scout.{round,attempt}` |
| `proposalSetQuorumReached{set_id, proposal_id, tie_break, at}` | `swarmwatch.proposal_set.quorum` at `at` (first per alternative), `ligus.proposal_set.tie_break` |
| `proposalSetAlternativeStopped{set_id, proposal_id, stopped_by, reason}` | `swarmwatch.proposal_set.stopped`: `proposal_set.stopped_by`, `ligus.proposal_set.stop_reason` (`quorum`, `tie_deadline`, `withdrawn`) |
| `proposalSetDecided{set_id, winner, at}` | `swarmwatch.proposal_set.decided`: `proposal_set.winner` (empty = none), first per set |
| `proposalReverted{proposal_id, at}` | `swarmwatch.proposal.reverted` (only for an applied proposal, as Ligus folds it) |
| `proposalSetRoundAdvanced{set_id, round}` / `proposalSetTuned` / `proposalSetPreflightRecorded{report{tests, baseUnchanged, hostsOnline}.status}` | `ligus.proposal_set.round` / `.tuned` / `.preflight` (statuses and `passed` only) |
| flow `routeDecision{triggerId, taskClass, chosen, preferred, explore, mode, shadowChoice, reason, epsilon}` | `swarmwatch.route.decision` with `turn.id` = the reply to the trigger, on that turn's run; `route.{task_class, chosen, preferred, explore, mode, shadow_choice}`, `ligus.route.{reason, epsilon}`; `mode=off` is dropped |
| flow `turnTagged{messageId, taskClass, role, arm, upstreamArm, handoffParcel, error, errorKind}` | on the turn's `swarmwatch.turn.completed`: `task.class`, `agent.role`, `experiment.arm`, `handoff.parcel`, `ligus.experiment.upstream_arm`, `ligus.turn.error_kind` |
| flow `handoff{from, to, via, messageId, parcel}` | explicit `handoff` edge between the two agents' runs; `handoff.parcel=true` on the sending turn when a parcel is present |
| flow `touch{messageId, agent, fileKey, repoKey, kind, proposalId}` | `swarmwatch.workspace.touch`: `file.key`, `repo.key`, `touch.kind`, `proposal.id`, on the producing turn's run |
| flow `progress{messageId, agent, units, kind}`; signal `progress{units, progressKind}` | `swarmwatch.progress`: `progress.units`, `progress.kind` (signal: the chat's primary run) |
| flow `edgeWait`, `recruit`, `routeStop` | `ligus.flow.edge_wait`, `ligus.flow.recruit`, `ligus.route.stop` (enums, numbers, pseudonymous host ids) |
| `coordinatorLeaseClaimed{lease{scope, scopeId, holder, epoch, leaseMs, reason, claimedAt}}` | `swarmwatch.coordinator.heartbeat`, beat `e<epoch>.claim`, `ligus.coordinator.claim_reason` |
| signal `coordinatorHeartbeat{scope, scopeId, holder, leaseMs, epoch, beat}` | `swarmwatch.coordinator.heartbeat`, beat `e<epoch>.<beat>` |
| signal `coordinatorReceived{scope, scopeId, beat, holder, epoch, member}` | `swarmwatch.coordinator.received`; when this device has no heartbeat for that beat, also a heartbeat with `ligus.coordinator.inferred=true` |
| `coordinatorLeaseReleased`, signal `leaseFenced` | `ligus.coordinator.released` / `.fenced` |
| signal `guardDecision{gate, verdict, subject, source, reason}` | `swarmwatch.guard.decision`; `reason` mapped to a known code (else `other`), `source` pseudonymised when it is a device id (UUID), else kept when id-shaped (else `x:<hash>`) |
| `joinApproved{subject}` | `swarmwatch.guard.decision` gate `device_join`, `accept`, subject `unknown`, reason `join_approved`, no source |
| signal `toolsSelected{server, offered, droppedCap, droppedCollision, droppedPolicy}` | `swarmwatch.tools.selected` + `ligus.tools.dropped_policy` |
| signal `hygiene{hygieneKind, count}` | `swarmwatch.hygiene` (`ci_config_changed` and `proposal_stale` are Ligus kinds beyond the list above) |
| signal `worktreeState{state, repoKey}` | `swarmwatch.worktree.state` |
| `dearthModeChanged`, `chatLockdownRaised`/`Cleared`, `proposalMarkedStale`, signal `throttle` | `ligus.guard.dearth` (enabled + counts), `ligus.guard.lockdown` (signal) / `_cleared`, `ligus.proposal.stale`, `ligus.throttle` |
| `WorkflowRun.leaseEpoch` | `ligus.workflow.lease_epoch` on `swarmwatch.workflow.run` |

Adaptations where Ligus differs from the contract:

- **Route decisions are keyed by the trigger** in Ligus, by the turn that
  ran here: the exporter holds a decision until the reply to its trigger is
  known and emits it on that turn's run. Agent keys (`<agent id>` or
  `primary`) become agent labels (as `agent.name` on turns: `agent-<6 hex>`
  from the pseudonym, or `primary`) so `chosen`, `preferred` and
  `shadow_choice` compare with the dance floor.
- **Identities are pseudonymised at decode** (O4): responder, origin and
  claiming devices, host ids, agent ids (roster, stages, producers, scouts,
  flow agent keys, route choices, hand-off ends), vote and refinement
  actors, proposal authors, lease holders and successors, coordinator
  members, admitted devices and device-id guard sources all become keyed
  pseudonyms; agent display names (`name`, `author`, `scoutName`) are
  dropped. Joins (agent ↔ turn ↔ proposal ↔ vote, host ↔ turn ↔ lease) work
  unchanged because every occurrence of one id gets the same pseudonym.
- **Turn tags arrive after the turn** (`turnTagged` is recorded when it
  finishes), so a finished turn's `swarmwatch.turn.completed` is emitted
  again with the tags at the same time and outcome (the assembled turn is
  unchanged); an abandoned turn's claim is re-emitted instead.
- **Beat numbers** count per holder process in Ligus and restart with it,
  so the contract's "unique per scope" beat is `e<epoch>.<beat>`.
- **Heartbeats are device-local** on the holder: a member's exporter infers
  a beat from its receipt, and synced lease claims give every device the
  holder, epoch and lease length. A release has no contract event, so a
  released scope shows as lapsed after its lease.
- **Scout assessments are votes** (contract: scores stay in proposal events).
- **Lockdowns, dearth mode and stale marks are not hygiene counts**: the
  raising device already records hygiene signals for them, so counting the
  synced events too would double count.
- **No quorum or decision re-verification**: the exporter reports the first
  `proposalSetQuorumReached` per alternative and the first
  `proposalSetDecided` per set; Ligus's fold additionally checks support and
  the human gate.

Dropped for privacy (never decoded or never kept): agent display names
(`name`, reply `author`, `scoutName`); set question, body, author and base
commit; scout rationale; round reasons; pre-flight notes; hand-off task,
names, branch, files, quality and parcel contents (only presence); route
scores and exclusions; recruit member ids; every mark, zone, agent profile
and beacon field (paths, patterns, notes, relay URL, branch; no colony
consumer); lockdown detail and raiser; dearth reason, brood paths, server
names and device ids (counts only), setter; join subjects; guard reasons
outside the known codes. File and repo keys are re-keyed at ingest as for
every source.
