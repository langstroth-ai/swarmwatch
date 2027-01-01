-- WS2 run graph: turns, cross-run link keys, per-run state, stall verdicts,
-- host liveness and hand-off wait on edges. See internal/rungraph.

-- Turns are derived, like runs: replaced per session by ReplaceGraph.
-- Timings are NULL when unknown (0 means measured as zero).
CREATE TABLE turns (
  id                 TEXT    PRIMARY KEY,
  run_id             TEXT    NOT NULL,
  runtime            TEXT    NOT NULL,
  session_id         TEXT    NOT NULL DEFAULT '',
  agent_name         TEXT    NOT NULL DEFAULT '',
  seq                INTEGER NOT NULL DEFAULT 0,
  trigger_id         TEXT    NOT NULL DEFAULT '',
  trigger_kind       TEXT    NOT NULL DEFAULT '',
  output_id          TEXT    NOT NULL DEFAULT '',
  open               INTEGER NOT NULL DEFAULT 0,
  outcome            TEXT    NOT NULL DEFAULT '', -- for open turns: the stall evaluator's verdict, if any
  error_type         TEXT    NOT NULL DEFAULT '',
  retry_of           TEXT    NOT NULL DEFAULT '',
  host_id            TEXT    NOT NULL DEFAULT '',
  endpoint           TEXT    NOT NULL DEFAULT '',
  triggered_ns       INTEGER NOT NULL DEFAULT 0,
  start_ns           INTEGER NOT NULL DEFAULT 0,
  end_ns             INTEGER NOT NULL DEFAULT 0,
  last_progress_ns   INTEGER NOT NULL DEFAULT 0,
  queue_ms           INTEGER,
  start_ms           INTEGER,
  ttft_ms            INTEGER,
  blocked_on_user_ms INTEGER,
  duration_ms        INTEGER,
  queue_evidence     TEXT    NOT NULL DEFAULT '',
  tool_calls         INTEGER NOT NULL DEFAULT 0,
  model_calls        INTEGER NOT NULL DEFAULT 0,
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
  cost_usd           REAL    NOT NULL DEFAULT 0
);
CREATE INDEX turns_run     ON turns (run_id, seq);
CREATE INDEX turns_session ON turns (runtime, session_id);
CREATE INDEX turns_start   ON turns (start_ns);
CREATE INDEX turns_open    ON turns (open) WHERE open = 1;

-- Cross-run link keys (rungraph/links.go), replaced per session. The time
-- is when the key was ready (provides) or claimed (needs); joining the two
-- per turn gives every individual hand-off wait.
CREATE TABLE run_links (
  run_id     TEXT    NOT NULL,
  turn_id    TEXT    NOT NULL DEFAULT '',
  role       TEXT    NOT NULL, -- provides | needs
  key        TEXT    NOT NULL,
  time_ns    INTEGER NOT NULL DEFAULT 0,
  meta       TEXT    NOT NULL DEFAULT '',
  runtime    TEXT    NOT NULL,
  session_id TEXT    NOT NULL DEFAULT '',
  PRIMARY KEY (run_id, role, key, turn_id)
) WITHOUT ROWID;
CREATE INDEX run_links_key     ON run_links (key, role);
CREATE INDEX run_links_session ON run_links (runtime, session_id);

-- Per-run state for the stall evaluator, replaced per session.
CREATE TABLE run_state (
  run_id           TEXT    PRIMARY KEY,
  runtime          TEXT    NOT NULL,
  session_id       TEXT    NOT NULL DEFAULT '',
  last_progress_ns INTEGER NOT NULL DEFAULT 0,
  open_turns       INTEGER NOT NULL DEFAULT 0,
  host_id          TEXT    NOT NULL DEFAULT '',
  endpoint         TEXT    NOT NULL DEFAULT '',
  workflow_run_id  TEXT    NOT NULL DEFAULT '',
  stage_id         TEXT    NOT NULL DEFAULT '',
  stage_kind       TEXT    NOT NULL DEFAULT '',
  stage_status     TEXT    NOT NULL DEFAULT '',
  gate_id          TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX run_state_session ON run_state (runtime, session_id);

-- Current stall verdicts, replaced as a set by the evaluator on every tick.
CREATE TABLE stalls (
  subject_kind  TEXT    NOT NULL, -- run | turn
  subject_id    TEXT    NOT NULL,
  run_id        TEXT    NOT NULL,
  root_id       TEXT    NOT NULL DEFAULT '',
  state         TEXT    NOT NULL,
  reason        TEXT    NOT NULL,
  since_ns      INTEGER NOT NULL DEFAULT 0,
  detail        TEXT    NOT NULL DEFAULT '',
  host_id       TEXT    NOT NULL DEFAULT '',
  endpoint      TEXT    NOT NULL DEFAULT '',
  gate_id       TEXT    NOT NULL DEFAULT '',
  evaluated_ns  INTEGER NOT NULL,
  PRIMARY KEY (subject_kind, subject_id)
) WITHOUT ROWID;

-- Host liveness from swarmwatch.host.* events.
CREATE TABLE host_liveness (
  host_id      TEXT    PRIMARY KEY,
  last_seen_ns INTEGER NOT NULL DEFAULT 0,
  offline_ns   INTEGER NOT NULL DEFAULT 0
);

-- Hand-off wait on edges (cross-run edges carry it; see model.Edge).
ALTER TABLE edges ADD COLUMN ready_ns   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE edges ADD COLUMN claimed_ns INTEGER NOT NULL DEFAULT 0;

-- Root recomputation after cross-run attachment walks children by parent.
CREATE INDEX runs_parent ON runs (parent_id);
CREATE INDEX runs_status ON runs (status);
