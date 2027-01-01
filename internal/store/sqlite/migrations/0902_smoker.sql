-- WS9 smoker mode (bee-inspired-design §10): maintenance windows that mute
-- alert notifications for named hosts or endpoints, with an expiry and an
-- append-only audit trail.

CREATE TABLE smoker_windows (
  id             TEXT    PRIMARY KEY,
  hosts          TEXT    NOT NULL DEFAULT '[]',
  endpoints      TEXT    NOT NULL DEFAULT '[]',
  rules          TEXT    NOT NULL DEFAULT '[]',
  reason         TEXT    NOT NULL DEFAULT '',
  start_ns       INTEGER NOT NULL,
  expires_ns     INTEGER NOT NULL,
  ended_ns       INTEGER NOT NULL DEFAULT 0, -- ended early
  expiry_logged  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX smoker_windows_expires ON smoker_windows (expires_ns);

CREATE TABLE smoker_audit (
  seq       INTEGER PRIMARY KEY AUTOINCREMENT,
  window_id TEXT    NOT NULL,
  action    TEXT    NOT NULL, -- created | ended | expired | suppressed
  alert_id  TEXT    NOT NULL DEFAULT '',
  rule      TEXT    NOT NULL DEFAULT '',
  detail    TEXT    NOT NULL DEFAULT '',
  at_ns     INTEGER NOT NULL
);
CREATE INDEX smoker_audit_at ON smoker_audit (at_ns);
