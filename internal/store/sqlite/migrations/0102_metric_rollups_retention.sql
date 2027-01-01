-- WS1: downsampled metric rollups and raw-data retention.
-- See internal/store/retention.go.

-- One row per (resolution, series, bucket). Gauges read avg = sum/count,
-- min, max, last; cumulative counters read last (or max); delta counters
-- read sum (the total over the bucket).
CREATE TABLE metric_rollups (
  resolution_s INTEGER NOT NULL,           -- 60 (1 m) or 3600 (1 h)
  name         TEXT    NOT NULL,
  runtime      TEXT    NOT NULL,
  labels       TEXT    NOT NULL DEFAULT '{}',
  bucket_ns    INTEGER NOT NULL,           -- bucket start, unix ns
  temporality  TEXT    NOT NULL DEFAULT '',
  count        INTEGER NOT NULL,
  sum          REAL    NOT NULL,
  min          REAL    NOT NULL,
  max          REAL    NOT NULL,
  last         REAL    NOT NULL,
  last_ns      INTEGER NOT NULL,
  PRIMARY KEY (resolution_s, name, runtime, labels, bucket_ns)
) WITHOUT ROWID;
CREATE INDEX metric_rollups_time ON metric_rollups (resolution_s, bucket_ns);

-- Watermarks of background jobs (e.g. 'rollup_60' = end of the last
-- rolled-up 1 m bucket, unix ns).
CREATE TABLE maintenance_state (
  key   TEXT    PRIMARY KEY,
  value INTEGER NOT NULL
) WITHOUT ROWID;

-- Time indexes for range rollups and retention deletes.
CREATE INDEX metric_points_time ON metric_points (time_ns);
CREATE INDEX events_time        ON events (time_ns);
