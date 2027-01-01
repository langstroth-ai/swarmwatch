-- swarmwatch SQLite schema v0. See docs/adr/0004-sqlite-schema-v0.md.
-- Times are unix nanoseconds (INTEGER). Attribute maps are JSON objects.

CREATE TABLE spans (
  trace_id           TEXT    NOT NULL,
  span_id            TEXT    NOT NULL,
  parent_span_id     TEXT    NOT NULL DEFAULT '',
  name               TEXT    NOT NULL,
  kind               TEXT    NOT NULL,
  runtime            TEXT    NOT NULL,
  session_id         TEXT    NOT NULL DEFAULT '',
  agent_id           TEXT    NOT NULL DEFAULT '',
  parent_agent_id    TEXT    NOT NULL DEFAULT '',
  agent_name         TEXT    NOT NULL DEFAULT '',
  model              TEXT    NOT NULL DEFAULT '',
  tool_name          TEXT    NOT NULL DEFAULT '',
  start_ns           INTEGER NOT NULL,
  end_ns             INTEGER NOT NULL,
  status_error       INTEGER NOT NULL DEFAULT 0,
  outcome            TEXT    NOT NULL DEFAULT '',
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
  cost_usd           REAL    NOT NULL DEFAULT 0,
  usage_reported     INTEGER NOT NULL DEFAULT 0,
  run_id             TEXT    NOT NULL DEFAULT '',
  attrs              TEXT    NOT NULL DEFAULT '{}',
  PRIMARY KEY (trace_id, span_id)
) WITHOUT ROWID;
CREATE INDEX spans_session ON spans (runtime, session_id);
CREATE INDEX spans_run     ON spans (run_id, start_ns);
CREATE INDEX spans_start   ON spans (start_ns);

CREATE TABLE events (
  id                 TEXT    PRIMARY KEY, -- content hash; replays are idempotent
  name               TEXT    NOT NULL,
  runtime            TEXT    NOT NULL,
  time_ns            INTEGER NOT NULL,
  trace_id           TEXT    NOT NULL DEFAULT '',
  span_id            TEXT    NOT NULL DEFAULT '',
  session_id         TEXT    NOT NULL DEFAULT '',
  agent_id           TEXT    NOT NULL DEFAULT '',
  parent_agent_id    TEXT    NOT NULL DEFAULT '',
  model              TEXT    NOT NULL DEFAULT '',
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
  cost_usd           REAL    NOT NULL DEFAULT 0,
  usage_reported     INTEGER NOT NULL DEFAULT 0,
  run_id             TEXT    NOT NULL DEFAULT '',
  attrs              TEXT    NOT NULL DEFAULT '{}'
);
CREATE INDEX events_session ON events (runtime, session_id);
CREATE INDEX events_run     ON events (run_id, time_ns);

-- Raw metric samples (OTLP metrics and scraped Prometheus). Local tier only;
-- see the ADR for rollups and retention.
CREATE TABLE metric_points (
  name        TEXT    NOT NULL,
  runtime     TEXT    NOT NULL,
  time_ns     INTEGER NOT NULL,
  value       REAL    NOT NULL,
  temporality TEXT    NOT NULL DEFAULT '',
  labels      TEXT    NOT NULL DEFAULT '{}'
);
CREATE INDEX metric_points_name_time ON metric_points (name, time_ns);

-- Runs and edges are derived, mutable rows: the assembler replaces a whole
-- session's graph on every pass.
CREATE TABLE runs (
  id                 TEXT    PRIMARY KEY,
  root_id            TEXT    NOT NULL,
  parent_id          TEXT    NOT NULL DEFAULT '',
  runtime            TEXT    NOT NULL,
  session_id         TEXT    NOT NULL DEFAULT '',
  agent_id           TEXT    NOT NULL DEFAULT '',
  agent_name         TEXT    NOT NULL DEFAULT '',
  status             TEXT    NOT NULL,
  start_ns           INTEGER NOT NULL,
  end_ns             INTEGER NOT NULL,
  turns              INTEGER NOT NULL DEFAULT 0,
  tool_calls         INTEGER NOT NULL DEFAULT 0,
  models             TEXT    NOT NULL DEFAULT '[]',
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
  cost_usd           REAL    NOT NULL DEFAULT 0,
  updated_at_ns      INTEGER NOT NULL
);
CREATE INDEX runs_root    ON runs (root_id);
CREATE INDEX runs_session ON runs (runtime, session_id);
CREATE INDEX runs_start   ON runs (start_ns);

CREATE TABLE edges (
  from_run   TEXT NOT NULL,
  to_run     TEXT NOT NULL,
  kind       TEXT NOT NULL,
  evidence   TEXT NOT NULL,
  confidence REAL NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  runtime    TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '', -- owning assembly unit; '' for cross-session edges
  PRIMARY KEY (from_run, to_run, kind)
) WITHOUT ROWID;
CREATE INDEX edges_to      ON edges (to_run);
CREATE INDEX edges_session ON edges (runtime, session_id);

-- The cost ledger is append-only. Corrections are new rows that reference
-- the row they correct; nothing is updated in place.
CREATE TABLE cost_records (
  id            TEXT    PRIMARY KEY,
  subject_kind  TEXT    NOT NULL,
  subject_id    TEXT    NOT NULL,
  billing_model TEXT    NOT NULL,
  quantity      REAL    NOT NULL,
  unit          TEXT    NOT NULL,
  rate          REAL    NOT NULL,
  amount_usd    REAL    NOT NULL,
  confidence    REAL    NOT NULL,
  source        TEXT    NOT NULL,
  start_ns      INTEGER NOT NULL,
  end_ns        INTEGER NOT NULL,
  corrects      TEXT    NOT NULL DEFAULT '',
  created_at_ns INTEGER NOT NULL
);
CREATE INDEX cost_records_subject ON cost_records (subject_kind, subject_id);
CREATE INDEX cost_records_time    ON cost_records (start_ns);
