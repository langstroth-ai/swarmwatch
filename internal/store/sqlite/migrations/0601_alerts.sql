-- Alerts (PLAN.md WS6, DESIGN.md §10): current alert instances and their
-- state transitions. Alert rows are mutable; history is append-only.

CREATE TABLE alerts (
  id          TEXT    PRIMARY KEY, -- hash of rule + labels
  rule        TEXT    NOT NULL,
  severity    TEXT    NOT NULL,
  labels      TEXT    NOT NULL DEFAULT '{}',
  state       TEXT    NOT NULL,   -- pending | firing | resolved
  value       REAL    NOT NULL,
  threshold   REAL    NOT NULL,
  summary     TEXT    NOT NULL DEFAULT '',
  since_ns    INTEGER NOT NULL,
  fired_ns    INTEGER NOT NULL DEFAULT 0,
  resolved_ns INTEGER NOT NULL DEFAULT 0,
  last_eval_ns INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX alerts_state ON alerts (state, since_ns);

CREATE TABLE alert_history (
  seq      INTEGER PRIMARY KEY AUTOINCREMENT,
  alert_id TEXT    NOT NULL,
  rule     TEXT    NOT NULL,
  severity TEXT    NOT NULL,
  labels   TEXT    NOT NULL DEFAULT '{}',
  state    TEXT    NOT NULL,
  value    REAL    NOT NULL,
  summary  TEXT    NOT NULL DEFAULT '',
  at_ns    INTEGER NOT NULL
);
CREATE INDEX alert_history_at ON alert_history (at_ns);
