# ADR 0004: SQLite schema v0 for spans, events, metric points, runs, edges and the cost ledger

- Status: accepted (phase 0)
- Schema: `internal/store/sqlite/migrations/0001_init.sql`

## Context

DESIGN.md §7 picks SQLite (pure Go, WAL) for the local and hub tiers and
ClickHouse for k8s, behind one store interface. The schema must support the
run-tree and roll-up queries the UI needs, be cheap to write at ~10⁴–10⁶
spans/day, and keep the cost ledger auditable.

## Decision

- **Driver:** `modernc.org/sqlite` (no cgo; trivial cross-compiles). WAL,
  `synchronous=NORMAL`, `busy_timeout=5000`, immediate transactions, one
  connection for now (single writer; read pool later).
- **Times** are unix-nanosecond INTEGERs; **attribute maps** are JSON text.
- **`spans`** — keyed `(trace_id, span_id)`, `WITHOUT ROWID`. Promoted
  columns for everything the assembler and UI filter on (kind, runtime,
  session, agent ids/name, model, tool, times, outcome, token columns,
  cost) plus `attrs` JSON for the rest. `run_id` is a derived tag written by
  the assembler. Insert is `ON CONFLICT DO NOTHING`, so replays are no-ops.
- **`events`** — log records; `id` is a content hash (runtime, name, time,
  trace/span, session, agent, attrs), which makes event writes idempotent
  too.
- **`metric_points`** — raw samples (OTLP metrics and scrapes) with JSON
  labels. Local tier only; when the user has Prometheus/VictoriaMetrics we
  query that instead (DESIGN.md §7). Rollups and retention are WS1.
- **`runs`, `edges`** — derived, mutable, replaced per session by
  `ReplaceGraph` in one transaction. `runs.root_id` makes a whole tree one
  indexed lookup; root roll-ups are subqueries over `root_id`. Edges carry
  `evidence`, `confidence`, `reason` and the owning session (empty for
  cross-session edges written by a later pass).
- **`cost_records`** — append-only ledger; corrections are new rows with
  `corrects` pointing at the corrected id. No UPDATE path exists in the
  store API.
- **No content table yet.** Content capture is off and redaction drops
  content before the store; when opt-in capture lands it gets its own table
  and TTL (DESIGN.md §7, §11).
- **Migrations** are numbered SQL files embedded in the binary and recorded
  in `schema_migrations`; never edit an applied migration, add a new one.

## Consequences

- + Whole-tree reads, root listing with roll-ups and session reassembly are
  each a few indexed queries.
- + The ledger is audit-friendly (append-only).
- − JSON attrs are not indexed; anything a view filters on must be promoted
  to a column via a new migration.
- − `metric_points` grows quickly with scraping; WS1 must add downsampled
  rollups and a retention job before scraping is on by default. Done:
  migration `0102` adds `metric_rollups` (1 m and 1 h buckets with count,
  sum, min, max, last) and `internal/retention` rolls up every minute (2 min
  lag for late samples) and prunes raw data after 30 days (`serve
  -retention`), never deleting points not yet in an hourly bucket. Late
  samples behind the watermark are not rolled up.
- The ClickHouse backend (phase 3) mirrors these tables; the store
  interface plus shared tests enforce parity.
