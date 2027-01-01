# swarmwatch phase-1 plan

> **Historical.** This is the phase-1 build plan as it was written in November 2026, kept because code comments refer to its workstreams (WS1–WS7). It is not a roadmap: current status is in the README and [CHANGELOG.md](../CHANGELOG.md), and plans are discussed in GitHub issues.

Status: 2026-11-13, after the phase-0 spike. Companion to
[DESIGN.md](DESIGN.md) §16 (phase 1 scope and acceptance) and
[spike/findings.md](spike/findings.md).

Phase 1 is the **local single binary**: OTLP + scrape ingest, Ligus
exporter, run-graph assembler, turn outcomes and timings, cost engine, UI
(swarm tree and timeline, leaderboard, cost, inference health), Grafana
dashboards, `swarmwatch env`, basic alerts.

## Where we start (the skeleton)

```
OTLP gRPC/HTTP ─> ingest.Receiver ─> pipeline.Pipeline ─┬─> normalize ─> redact ─> store.WriteBatch
                                                         └─> rungraph.Assemble (per touched session) ─> store.ReplaceGraph
Prometheus ─> scrape.Scraper ─> pipeline.Write                        store.Store <── api.Server (/api/v1) <── ui/
```

Working and tested on real fixtures: OTLP receiver (gRPC, HTTP JSON and
protobuf, token), Claude Code + Copilot CLI normalisation, redaction (DB
grep test), SQLite schema v0, session-level run-tree assembly with
trace/explicit/inferred edges, JSON API (runs, tree, spans, ledger), React
UI (run list and tree), llama.cpp health profile, price table and energy
math, Ligus wire types and reader, `serve | env | record | replay | scrape`.

## Rules that keep parallel work from colliding

1. **Own your packages.** Each workstream below owns a set of
   directories. Changes outside them go in a separate, small PR that the
   owning stream reviews.
2. **Shared vocabulary is additive.** `internal/model` is shared by all.
   Add fields and constants; never rename or repurpose them in phase 1.
   Coordinate any new `Kind`, `EdgeKind` or `Outcome` value in the PR
   description.
3. **Store changes = interface method + migration + test.** Add methods to
   `store.Store`; never change existing signatures. Migrations are numbered
   by workstream so they never clash: WS1 `01xx`, WS2 `02xx`, WS3 `03xx`,
   WS5 `05xx`, WS6 `06xx`, WS7 `07xx` (files `internal/store/sqlite/migrations/0NNN_*.sql`;
   `0001_init.sql` is the base). Migrations only add tables, columns or
   indexes.
4. **API is versioned and additive.** New endpoints go under `/api/v1` in a
   new file in `internal/api` (`cost.go`, `health.go`, …) and one
   registration line in `Handler()`. The UI's `ui/src/api.ts` types mirror
   the Go JSON; the stream that adds an endpoint adds its types there.
5. **Fixture-first.** Every behaviour that depends on a source's telemetry
   gets a sanitised fixture under `testdata/` (ADR 0002) and a test that
   replays it. Acceptance tests live next to the package that satisfies
   them and are named `TestAcceptance<N>_…`.
6. **CI is the gate:** `go test -race`, golangci-lint, UI typecheck/tests/
   build, fixture privacy check, 80 MB size budget, serve smoke test.

## Workstreams

### WS1 — Ingest, normalisation and scrape profiles

Owns: `internal/ingest`, `internal/normalize`, `internal/redact`,
`internal/scrape`, `internal/sanitize`, `tools/`, `testdata/otlp`,
`testdata/llamacpp`, `testdata/vllm`, `cmd/swarmwatch/{env,record,scrape}.go`,
migrations `01xx`.

- Normalise outcomes and errors: Claude Code `api_error` / `api_refusal`
  (→ `error` / `refused`), `success=false`, span status; Copilot error spans.
  Capture fixtures for each.
- Capture more fixtures: nested Claude Code subagents (`parent_agent_id`),
  Claude Code with traces **off**, Copilot `session.shutdown`
  (`total_premium_requests`), Codex and Gemini CLI (mappers + `env`).
- Scrape profiles: vLLM (synthetic fixture until a real server exists),
  Ollama poller (`/api/ps`), `/slots` polling for llama.cpp alongside
  `/metrics`, scrape targets from a config file.
- Metric storage: rollups (1 m / 1 h) and retention for `metric_points`
  and raw spans (30 days).
- Billing identifiers ([ADR 0005](adr/0005-billing-accounts.md)):
  `organization.id` is decided and done (keyed hash into a billing account
  in `redact`; unknown org/account-like keys dropped). Remaining: map new
  provider identifiers as fixtures show them (OpenAI org/project, Google
  project, Azure subscription/deployment, Bedrock account; Copilot has
  none today), always with a fixture and a DB-grep case.
- Receiver hardening: OTLP partial-success responses, `Retry-After` on
  back-pressure, body limits per signal, TLS when not on localhost.
- Ingest performance (acceptance 8): keep ≥ 1k spans/s with the benchmark
  in `internal/pipeline/bench_test.go`.

Interfaces it provides: `ingest.Sink`; `normalize.{Traces,Logs,Metrics}`
returning `model` records; `scrape.Parse`, `scrape.Health` and future
`scrape.<Server>Health`; the `redact.Policy`.

### WS2 — Run graph: turns, outcomes, timings, stalls

Owns: `internal/rungraph`, `internal/pipeline`, migrations `02xx`,
`cmd/swarmwatch/wrap.go` (new).

- Turn records: promote turns to a first-class table (turn id, run,
  trigger, outcome, `queue_ms`, `start_ms`, `ttft_ms`,
  `blocked_on_user_ms`, `duration_ms`, tool count) derived during assembly.
- Outcome classification: `empty` (completed, blank, no tools),
  `abandoned` (never completed; host gone or stale past policy), `timeout`.
- Stall detection with reasons (awaiting gate, host offline, queued on
  endpoint, unknown) evaluated on a ticker, not only on ingest.
- Derived metrics per tree: depth, fan-out, critical path, self vs total
  cost.
- Cross-session edges: second pass over runs for `TRACEPARENT`-propagated
  child CLIs (`swarmwatch wrap -- <cli>` sets `TRACEPARENT` and
  `SWARMWATCH_RUN_ID`), Ligus hand-offs (from WS5 records) and workflow
  `stage`/`gate` edges.
- Debounced assembly: coalesce touched sessions per tick so long sessions
  don't make ingest quadratic.
- Turn ↔ endpoint join (inferred): turns whose model call hit a local
  endpoint in a window with `requests_deferred > 0` get queue time
  (acceptance 5, with WS1).

Interfaces: `rungraph.Assemble` (pure; keep it so), a new
`rungraph.Turns(...)`, store methods `ReplaceGraph`, `Turns`, `Stalls`.

### WS3 — Cost engine

Owns: `internal/cost`, `internal/ledger` (new: writes ledger rows from
runs), `cmd/swarmwatch/statusline.go` (new), migrations `03xx`.

- Metered: seed the price table from LiteLLM's
  `model_prices_and_context_window.json` (download at build or first run,
  pinned + effective-dated), overrides from config; write metered rows per
  model call; store the runtime estimate alongside and expose the delta.
- Subscription: plan catalog (config), Claude Code status-line forwarder
  (`swarmwatch statusline` posts `rate_limits.*` to the receiver), Copilot
  AI credits from `nano_aiu` (Σ chat spans / 1e9; finding 4) against a
  configured monthly allowance; amortised effective cost vs API-equivalent
  value, labelled separately and never summed.
- Compute: power from scraped metrics (node_exporter hwmon, AMD/DCGM
  exporters, wall meter) → `EnergyModel` → per-host energy cost with tariff
  (time-of-use, seasonal, solar share); per-turn split by token weight with
  the **idle bucket kept separate** (maintainer default; spreading is an
  option); α/β from measured prefill/decode throughput.
- Roll-ups by turn → run → root → agent → billing model → billing account;
  API `/api/v1/cost?group_by=…&from=&to=`.
- Billing accounts ([ADR 0005](adr/0005-billing-accounts.md)): the
  minimum is in (`billing_accounts`, `billing_account_identifiers`,
  `cost_records.billing_account_id`, migration `0301`). Remaining: ledger
  writer copies `swarmwatch.billing_account.id` from the turn's spans onto
  each row; config-declared accounts (Copilot seat, local-energy host,
  plan and price source per account); `GET /api/v1/billing-accounts` and
  label/kind/merge endpoints showing labels or `ba_` prefixes only; cost
  centres as labels for grouping. Per-tenant keys, rotation, RBAC on
  mappings and chargeback exports are planned later.

Interfaces: `cost.PriceTable`, `cost.EnergyModel`, `cost.Split`,
`store.AppendCost/Ledger` (append-only; corrections reference `corrects`),
`store.RecordBillingSightings/BillingAccounts/LabelBillingAccount`.

### WS4 — Web UI views

Owns: `ui/` (except `ui/src/api.ts` types added by the endpoint's owner),
`internal/api/ui*.go`.

- Swarm view: tree + timeline (Gantt of runs, critical path highlighted)
  with elkjs layout; dashed inferred edges; stalled nodes with reason;
  click a run/turn for model calls, tools, endpoint, cost; replay scrubber
  later.
- Agent leaderboard (turn counts and outcome rates, p50/p95 timings, tools
  per turn, proposals approved/rejected/revised, cost per successful turn).
- Cost breakdown (stacked by billing model, plan-window gauges, energy).
- Inference health per endpoint (slots, queue, prefix cache, tok/s,
  acceptance, context pressure) with turn-latency overlay.
- Works against fixtures replayed into a DB (`swarmwatch replay`) so it can
  progress before the backend endpoints are final: build against the
  documented JSON first, wire up when the endpoint lands.

### WS5 — Ligus exporter

Owns: `internal/ligus`, `cmd/swarmwatch/ligus.go`, `testdata/ligus`,
migrations `05xx`.

- `swarmwatch ligus [-ligus <bin> | -facts <file|dir|->]`: read Ligus's
  content-free facts export (`ligus facts export --jsonl --since <cursor>`,
  DESIGN.md §6.3) with a persisted cursor, map facts to `model` spans/events
  (turns, proposals, workflow stages, hosts, agents, leases, guard signals)
  and write them through `pipeline.Write`, with `runtime=ligus`. (It first
  tailed `hive.db`; that reader was removed: swarmwatch never opens Ligus's
  database.)
- Proposal metrics: approvals, rejections, revises (`requestChanges`), time
  to decision, approval rate, revise loops.
- Workflow runs → stage runs + `stage`/`gate` edges (records for WS2's
  cross-session pass).
- Join Ligus turns to runtime OTel (inferred, by agent runtime + host + time).
- Dashboard parity test against `ligus serve`'s definitions.
- Optional later: `ligus serve` HTTP/SSE source for remote boxes.

### WS6 — Prometheus exposition, Grafana dashboards, alerts

Owns: `internal/metrics` (new), `internal/alert` (new), `deploy/grafana/`
(new), migrations `06xx`.

- `/metrics` on the API listener: `swarmwatch_agent_turns_total{outcome}`,
  `swarmwatch_run_*`, `swarmwatch_cost_usd_total{billing_model}`,
  inference-health gauges re-emitted from scrapes.
- Provisioned Grafana dashboards (JSON) for the home-lab persona,
  generic (no lab hostnames).
- Basic rule engine: error/empty-rate, stall > T, fan-out/depth, plan
  window 80/95%, daily spend, host offline, KV/prefix-cache/spec-acceptance
  drops; notifiers webhook + ntfy; Prometheus rule-file export.

### WS7 — Calibration & claims

Owns: `internal/calibrate` (new), `internal/claims` (new),
`internal/api/calibration.go`, `testdata/calibration` (new), migrations
`07xx`.

Agents' own statements ("I'm 90% sure", "done, I closed the three
proposals", "this takes about an hour") are excluded from control signals
today because they are uncalibrated (docs/brand/bee-inspired-design.md §2,
§20). WS7 measures them so they can be used once, and only where, they
have earned it.

- **Capture self-reports as attributes.** Stated confidence (0–1), claims
  of completion or action ("closed proposals 12, 14", "tests pass",
  "committed"), effort estimates. Only from **structured** sources: a
  Ligus message/proposal field, an MCP `report` tool, or
  `swarmwatch.claim.*` / `swarmwatch.self_report.*` span attributes. Never
  by parsing message text: content capture stays off (DESIGN.md §11).
- **Record outcomes** against the turn or proposal that made the claim:
  proposal approved / rejected / revised / reverted (WS5), CI and test
  results (CI webhook or `swarmwatch wrap` exit status), human edit
  distance between proposed and applied change (line counts from Ligus,
  not content), follow-up fix turns on the same proposal or branch within
  a window (WS2 graph).
- **Calibration per agent × model × task type.** Reliability curves
  (binned stated confidence vs observed success rate), Brier score (and
  its reliability/resolution split), rolling windows (7 d / 30 d / all),
  Wilson or bootstrap confidence intervals. Minimum sample sizes per cell
  (default 30 outcomes; below it the cell reports "insufficient data" and
  falls back to agent × model, then agent). Effort estimates scored as
  log-ratio of estimated to actual duration.
- **Claim verification against the event log.** Each action claim is
  checked against what the log shows: an agent saying it closed proposals
  when the log has no such decision events is a **contradicted** claim.
  States: verified, contradicted, unverifiable (no source covers it).
  Per-agent claim-accuracy rate = verified / (verified + contradicted),
  unverifiable counted separately; a contradicted claim and an accuracy
  drop below threshold are alerts (WS6 rule).
- **Hard signals first.** Prefer outcomes the system measures (decisions,
  CI, reverts, edit distance). LLM-as-judge only for fuzzy outcomes
  ("did the summary answer the question"), sampled (not every turn), with
  the judge's model and prompt version recorded and a human-graded subset
  to check the judge.
- **Optional offline calibration.** An existing judge-graded
  benchmark harness can feed per-model priors: run a fixed task set,
  record stated confidence and graded outcome, import as a separate
  `source=offline` series. Never mixed silently with live outcomes.
- **Publish, don't route.** swarmwatch publishes scores
  (`/api/v1/calibration`, `swarmwatch_agent_brier{agent,model,task_type}`,
  `swarmwatch_agent_claim_accuracy{agent}` via WS6) and the leaderboard
  shows them (WS4). Ligus consumes them for routing and quorum weighting
  (e.g. discount a calibrated-overconfident agent's vote); swarmwatch
  never routes (DESIGN.md non-goal).

Interfaces: `calibrate.Score(outcomes) → {brier, curve, n, ci}` (pure),
`claims.Verify(claim, events) → state` (pure), store methods
`AppendClaims`, `AppendOutcomes`, `Calibration(filter)`. Depends on WS5
(proposal outcomes, Ligus structured claims) and WS2 (turn ids, follow-up
fix turns); task type comes from Ligus task class or agent name until a
classifier exists.

Acceptance (WS7, not in DESIGN.md §16; scores need weeks of data, so
phase 1 delivers capture, verification and the math on fixtures):

| # | Acceptance | Test |
|---|---|---|
| C1 | Structured self-reports (confidence, claim, estimate) on a Ligus fixture are stored as attributes; no message text is stored (DB grep) | `TestAcceptanceC1_…` |
| C2 | Synthetic outcomes with known calibration → Brier score and reliability bins match hand-computed values; a cell with n < minimum reports insufficient data | `TestAcceptanceC2_…` |
| C3 | Agent claims "closed proposals A, B" with only A's decision in the log → one verified, one contradicted; claim accuracy 0.5; alert fires | `TestAcceptanceC3_…` |
| C4 | Approved → reverted proposal counts as a failure in the rolling window; follow-up fix turn within the window is linked | `TestAcceptanceC4_…` |
| C5 | Offline (`source=offline`) and live series stay separate in the API | `TestAcceptanceC5_…` |

## Phase-1 acceptance tests → owners

| # | Acceptance (DESIGN.md §16) | Owner(s) | State |
|---|---|---|---|
| 1 | Claude Code session with two subagents → one root, two `spawn` children; tokens and cost = `token.usage`/`cost.usage` within 1% | WS2 (+WS3 for price-table cost) | **passing** (`rungraph.TestClaudeCodeTwoSubagents`) on the runtime estimate; WS3 adds the price-table figure |
| 2 | Ligus workflow agent → gate → agent: stage runs, `gate` edge, stall "awaiting gate"; `turns.by_agent_7d` and `workflows.*` match `ligus serve` | WS5 + WS2 | fixture + reader ready |
| 3 | Empty reply → `empty`; never-completed stream after host death → `abandoned` | WS2 (+WS5 for Ligus, WS1 for CLI errors) | open |
| 4 | Proposals: approve/reject/request-changes counted; approval rate and revise count correct | WS5 (+WS6 metric) | vote fold done |
| 5 | llama.cpp (two slots, spec decoding): busy slots, deferred, prompt/gen tok/s, acceptance = accepted/draft; turn in a deferred window shows queue time | WS1 + WS2 + WS4 | health math **passing** on real fixtures; turn join open |
| 6 | 300 W × 1 h × $0.20/kWh, PSU 0.9 → $0.0667; 3:1 token split | WS3 | **passing** (`cost.TestEnergyAcceptance`); power ingestion open |
| 7 | Content capture off → no stored row contains any fixture prompt string (DB grep) | WS1 (all streams keep it green) | **passing** (`pipeline.TestContentNeverStored`) |
| 8 | Binary < 80 MB, starts < 1 s, ingests 1k spans/s | WS1 (cross-cutting) | **passing** today: 18.6 MB, ~40 ms, ~6.3k spans/s; CI enforces size |

## Suggested order and dependencies

- WS1, WS3, WS4, WS5 can start immediately and in parallel.
- WS7 starts with the pure math (`calibrate`, `claims`) and fixtures; live
  outcomes follow WS5's proposal records and WS2's turns.
- WS2 starts with turns/outcomes (no deps); cross-session edges consume
  WS5's records later.
- WS6 starts with `/metrics` over existing tables; alerts after WS2 stalls
  and WS3 plan windows.
- Integration checkpoint: a single fixture set (Claude Code + Copilot +
  llama.cpp + Ligus synthetic) replayed by the CI smoke test shows every
  phase-1 view populated.

## Out of phase 1 (tracked)

Hub/agent mode, exact GPU attribution and the OpenAI-compatible tap
(phase 2); Helm, ClickHouse, `k8sattributes`, OpenCost (phase 3); operator
and CRDs (phase 4); multi-tenancy, SCIM provisioning, custom roles and cost
governance later.
