-- Calibration & claims (PLAN.md WS7). Self-reports, claims and outcomes come
-- from structured sources only; no message text is stored.

CREATE TABLE self_reports (
  id           TEXT    PRIMARY KEY,
  subject_kind TEXT    NOT NULL,
  subject_id   TEXT    NOT NULL,
  agent        TEXT    NOT NULL,
  model        TEXT    NOT NULL DEFAULT '',
  task_type    TEXT    NOT NULL DEFAULT '',
  runtime      TEXT    NOT NULL DEFAULT '',
  session_id   TEXT    NOT NULL DEFAULT '',
  confidence   REAL,                       -- NULL = no stated confidence
  estimate_s   REAL    NOT NULL DEFAULT 0,
  source       TEXT    NOT NULL,           -- live | offline
  origin       TEXT    NOT NULL,
  time_ns      INTEGER NOT NULL
);
CREATE INDEX self_reports_subject ON self_reports (subject_kind, subject_id);
CREATE INDEX self_reports_cell    ON self_reports (source, agent, model, task_type, time_ns);

CREATE TABLE claims (
  id           TEXT    PRIMARY KEY,
  subject_kind TEXT    NOT NULL,
  subject_id   TEXT    NOT NULL,
  agent        TEXT    NOT NULL,
  model        TEXT    NOT NULL DEFAULT '',
  task_type    TEXT    NOT NULL DEFAULT '',
  runtime      TEXT    NOT NULL DEFAULT '',
  session_id   TEXT    NOT NULL DEFAULT '',
  kind         TEXT    NOT NULL,
  targets      TEXT    NOT NULL DEFAULT '[]',
  origin       TEXT    NOT NULL,
  time_ns      INTEGER NOT NULL,
  state        TEXT    NOT NULL,
  results      TEXT    NOT NULL DEFAULT '[]',
  checked_ns   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX claims_agent ON claims (agent, time_ns);
CREATE INDEX claims_state ON claims (state, time_ns);

CREATE TABLE outcomes (
  id                   TEXT    PRIMARY KEY,
  subject_kind         TEXT    NOT NULL,
  subject_id           TEXT    NOT NULL,
  kind                 TEXT    NOT NULL,
  success              INTEGER NOT NULL,
  value                REAL    NOT NULL DEFAULT 0,
  actual_s             REAL    NOT NULL DEFAULT 0,
  source               TEXT    NOT NULL,
  time_ns              INTEGER NOT NULL,
  linked               TEXT    NOT NULL DEFAULT '[]',
  judge_model          TEXT    NOT NULL DEFAULT '',
  judge_prompt_version TEXT    NOT NULL DEFAULT '',
  human_graded         INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX outcomes_subject ON outcomes (subject_kind, subject_id);
