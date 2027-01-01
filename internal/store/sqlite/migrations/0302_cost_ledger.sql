-- WS3 cost engine: ledger detail columns, plan-window samples, cost-centre
-- rules and writer cursors. Additive only (PLAN.md rule 3).

ALTER TABLE cost_records ADD COLUMN ledger_key           TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN runtime              TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN session_id           TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN run_id               TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN turn_id              TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN model                TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN agent_name           TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN host                 TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN bucket               TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN api_equiv_usd        REAL    NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN runtime_estimate_usd REAL    NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN has_estimate         INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN plan_units           REAL    NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN plan_unit            TEXT    NOT NULL DEFAULT '';
ALTER TABLE cost_records ADD COLUMN kwh                  REAL    NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN input_tokens         INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN output_tokens        INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN cache_read_tokens    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN cache_write_tokens   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cost_records ADD COLUMN reasoning_tokens     INTEGER NOT NULL DEFAULT 0;

CREATE INDEX cost_records_ledger_key ON cost_records (ledger_key);
CREATE INDEX cost_records_corrects   ON cost_records (corrects) WHERE corrects != '';
CREATE INDEX cost_records_session    ON cost_records (runtime, session_id);
CREATE INDEX cost_records_host       ON cost_records (host, start_ns) WHERE host != '';
CREATE INDEX cost_records_run        ON cost_records (run_id);

-- Plan-window observations (Claude Code status line rate_limits.*, or
-- counted windows). Raw provider ids never appear here; the account is
-- the billing-account id, or resolved later from the session's ledger.
CREATE TABLE plan_window_samples (
  time_ns      INTEGER NOT NULL,
  source       TEXT    NOT NULL,             -- statusline, counted, ...
  runtime      TEXT    NOT NULL DEFAULT '',
  session_id   TEXT    NOT NULL DEFAULT '',
  account_id   TEXT    NOT NULL DEFAULT '',
  window       TEXT    NOT NULL,             -- five_hour, seven_day, spend_limit, monthly
  used_ratio   REAL    NOT NULL,             -- 0..1
  resets_at_ns INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (source, runtime, session_id, account_id, window, time_ns)
) WITHOUT ROWID;
CREATE INDEX plan_window_samples_time ON plan_window_samples (window, time_ns);

-- Cost centres are labels: a rule maps an account, agent or host to a
-- cost-centre name. Agent and host rules win over account rules.
CREATE TABLE cost_center_rules (
  match_kind  TEXT NOT NULL,  -- account | agent | host
  match_value TEXT NOT NULL,  -- account id (ba_...) or label, agent name, host name
  cost_center TEXT NOT NULL,
  PRIMARY KEY (match_kind, match_value)
) WITHOUT ROWID;

-- Writer progress (e.g. the last settled energy window per host).
CREATE TABLE ledger_cursors (
  name     TEXT PRIMARY KEY,
  value_ns INTEGER NOT NULL
) WITHOUT ROWID;
