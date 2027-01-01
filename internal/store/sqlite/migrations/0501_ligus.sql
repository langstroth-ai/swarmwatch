-- Ligus exporter (PLAN.md WS5; docs/spike/ligus-exporter.md). Mutable entity
-- rows derived from a Ligus/Hive event log, plus the exporter's checkpoint.
-- No message, proposal, prompt or diff text is ever stored: only ids,
-- statuses, times, counts and lengths.

CREATE TABLE ligus_checkpoints (
  source        TEXT    PRIMARY KEY, -- absolute path of the hive.db read
  cursor        INTEGER NOT NULL,    -- last events.row_id processed
  state         BLOB    NOT NULL,    -- exporter fold state (JSON)
  updated_at_ns INTEGER NOT NULL
);

CREATE TABLE ligus_turns (
  message_id     TEXT    PRIMARY KEY,
  span_id        TEXT    NOT NULL,    -- turn id used by spans and the cost ledger
  workspace_id   TEXT    NOT NULL,
  chat_id        TEXT    NOT NULL,
  agent_id       TEXT    NOT NULL DEFAULT '',
  agent_name     TEXT    NOT NULL DEFAULT '',
  runtime_id     TEXT    NOT NULL DEFAULT '',
  role           TEXT    NOT NULL,
  msg_kind       TEXT    NOT NULL,
  trigger_id     TEXT    NOT NULL DEFAULT '',
  host_id        TEXT    NOT NULL DEFAULT '',
  run_id         TEXT    NOT NULL,
  retry_of       TEXT    NOT NULL DEFAULT '',
  created_ns     INTEGER NOT NULL,
  triggered_ns   INTEGER NOT NULL DEFAULT 0,
  claimed_ns     INTEGER NOT NULL DEFAULT 0,
  first_chunk_ns INTEGER NOT NULL DEFAULT 0,
  completed_ns   INTEGER NOT NULL DEFAULT 0,
  outcome        TEXT    NOT NULL DEFAULT '',
  body_len       INTEGER NOT NULL DEFAULT 0,
  tool_calls     INTEGER NOT NULL DEFAULT 0,
  streaming      INTEGER NOT NULL DEFAULT 0,
  removed        INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX ligus_turns_chat    ON ligus_turns (chat_id, created_ns);
CREATE INDEX ligus_turns_span    ON ligus_turns (span_id);
CREATE INDEX ligus_turns_created ON ligus_turns (workspace_id, created_ns);

CREATE TABLE ligus_proposals (
  id                 TEXT    PRIMARY KEY,
  workspace_id       TEXT    NOT NULL,
  chat_id            TEXT    NOT NULL,
  kind               TEXT    NOT NULL,
  status             TEXT    NOT NULL,
  recount_status     TEXT    NOT NULL,
  producing_agent_id TEXT    NOT NULL DEFAULT '',
  run_id             TEXT    NOT NULL,
  required_approvals INTEGER NOT NULL DEFAULT 0,
  approvals          INTEGER NOT NULL DEFAULT 0,
  rejections         INTEGER NOT NULL DEFAULT 0,
  revises            INTEGER NOT NULL DEFAULT 0,
  comments           INTEGER NOT NULL DEFAULT 0,
  revision           INTEGER NOT NULL DEFAULT 0,
  parent_id          TEXT    NOT NULL DEFAULT '',
  superseded_by      TEXT    NOT NULL DEFAULT '',
  dismissed          INTEGER NOT NULL DEFAULT 0,
  diff_lines_added   INTEGER NOT NULL DEFAULT 0,
  diff_lines_removed INTEGER NOT NULL DEFAULT 0,
  changed_files      INTEGER NOT NULL DEFAULT 0,
  created_ns         INTEGER NOT NULL,
  decided_ns         INTEGER NOT NULL DEFAULT 0,
  applied_ns         INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX ligus_proposals_created ON ligus_proposals (workspace_id, created_ns);

CREATE TABLE ligus_workflow_runs (
  id            TEXT    PRIMARY KEY,
  workspace_id  TEXT    NOT NULL,
  chat_id       TEXT    NOT NULL,
  definition_id TEXT    NOT NULL,
  name          TEXT    NOT NULL DEFAULT '',
  status        TEXT    NOT NULL,
  run_id        TEXT    NOT NULL,
  started_ns    INTEGER NOT NULL,
  updated_ns    INTEGER NOT NULL,
  ended_ns      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX ligus_workflow_runs_started ON ligus_workflow_runs (workspace_id, started_ns);

CREATE TABLE ligus_stage_runs (
  workflow_run_id TEXT    NOT NULL,
  node_id         TEXT    NOT NULL,
  chat_id         TEXT    NOT NULL,
  name            TEXT    NOT NULL DEFAULT '',
  kind            TEXT    NOT NULL,
  agent_id        TEXT    NOT NULL DEFAULT '',
  status          TEXT    NOT NULL,
  message_id      TEXT    NOT NULL DEFAULT '',
  proposal_id     TEXT    NOT NULL DEFAULT '',
  attempts        INTEGER NOT NULL DEFAULT 0,
  run_id          TEXT    NOT NULL,
  turn_run_id     TEXT    NOT NULL DEFAULT '',
  started_ns      INTEGER NOT NULL DEFAULT 0,
  status_since_ns INTEGER NOT NULL DEFAULT 0,
  ended_ns        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (workflow_run_id, node_id)
) WITHOUT ROWID;
CREATE INDEX ligus_stage_runs_status ON ligus_stage_runs (status, status_since_ns);

CREATE TABLE ligus_hosts (
  id           TEXT    NOT NULL,
  workspace_id TEXT    NOT NULL,
  kind         TEXT    NOT NULL,
  last_seen_ns INTEGER NOT NULL DEFAULT 0,
  removed      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (workspace_id, id)
) WITHOUT ROWID;

CREATE TABLE ligus_agents (
  id           TEXT    NOT NULL,
  workspace_id TEXT    NOT NULL,
  name         TEXT    NOT NULL DEFAULT '',
  runtime_id   TEXT    NOT NULL DEFAULT '',
  host_id      TEXT    NOT NULL DEFAULT '',
  removed      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (workspace_id, id)
) WITHOUT ROWID;

-- Edges the exporter knows (stage, gate, handoff, retry) or infers (turn to
-- runtime OTel). The run-graph cross-session pass (WS2) consumes them.
CREATE TABLE ligus_edge_hints (
  from_run   TEXT NOT NULL,
  to_run     TEXT NOT NULL,
  kind       TEXT NOT NULL,
  evidence   TEXT NOT NULL,
  confidence REAL NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (from_run, to_run, kind)
) WITHOUT ROWID;
