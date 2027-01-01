package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// ScrubVersion is the version of the stored-data privacy policy that
// ScrubExisting applies. Bump it when the attribute allowlist drops
// something earlier versions kept, so existing rows are cleaned again.
const ScrubVersion = 1

// metaScrub records the ScrubVersion a database was last scrubbed to.
const metaScrub = "privacy_scrub_version"

// Scrubber re-applies the ingest privacy policy to stored rows. Each func
// edits its map in place; Name returns the replacement of a record name.
type Scrubber struct {
	Attrs       func(runtime string, a map[string]string)
	Labels      func(runtime string, a map[string]string)
	AlertLabels func(a map[string]string)
	Name        func(string) string
}

// ScrubStats counts the rows a scrub changed, per table.
type ScrubStats struct {
	Spans, Events, MetricPoints, Rollups, Alerts, AlertHistory int64
}

// Total is the number of rows changed.
func (s ScrubStats) Total() int64 {
	return s.Spans + s.Events + s.MetricPoints + s.Rollups + s.Alerts + s.AlertHistory
}

// NeedsScrub reports whether the database holds rows written under an
// older privacy policy than ScrubVersion.
func (s *Store) NeedsScrub(ctx context.Context) (bool, error) {
	v, err := s.Meta(ctx, metaScrub)
	if err != nil {
		return false, err
	}
	if n, _ := strconv.Atoi(v); n >= ScrubVersion {
		return false, nil
	}
	// A database with no telemetry yet has nothing to clean.
	var rows int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM spans) + EXISTS (SELECT 1 FROM events) +
		EXISTS (SELECT 1 FROM metric_points) + EXISTS (SELECT 1 FROM metric_rollups) + EXISTS (SELECT 1 FROM alert_history)`).Scan(&rows); err != nil {
		return false, err
	}
	if rows == 0 {
		return false, s.SetMeta(ctx, metaScrub, strconv.Itoa(ScrubVersion))
	}
	return true, nil
}

// scrubBatch is how many rows one scrub transaction rewrites.
const scrubBatch = 2000

// ScrubExisting re-applies sc to every stored span and event (attributes
// and names), metric point and rollup (labels) and alert (labels and
// summary), then records ScrubVersion. It runs in batches so a running
// server keeps ingesting between them, turns on secure_delete so the
// replaced values are overwritten in the file, and checkpoints the WAL at
// the end. Free pages and backups taken earlier still hold old bytes: run
// Vacuum afterwards, and delete or re-take older backups.
func (s *Store) ScrubExisting(ctx context.Context, sc Scrubber, progress func(table string, changed int64)) (ScrubStats, error) {
	var st ScrubStats
	if progress == nil {
		progress = func(string, int64) {}
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA secure_delete = ON`); err != nil {
		return st, fmt.Errorf("secure_delete: %w", err)
	}
	defer s.db.ExecContext(context.WithoutCancel(ctx), `PRAGMA secure_delete = OFF`) //nolint:errcheck // best effort
	var err error
	if st.Spans, err = s.scrubRecords(ctx, "spans", sc); err != nil {
		return st, err
	}
	progress("spans", st.Spans)
	if st.Events, err = s.scrubRecords(ctx, "events", sc); err != nil {
		return st, err
	}
	progress("events", st.Events)
	if st.MetricPoints, err = s.scrubPointLabels(ctx, sc); err != nil {
		return st, err
	}
	progress("metric_points", st.MetricPoints)
	if st.Rollups, err = s.scrubRollups(ctx, sc); err != nil {
		return st, err
	}
	progress("metric_rollups", st.Rollups)
	if st.Alerts, err = s.scrubAlerts(ctx, "alerts", "id", sc); err != nil {
		return st, err
	}
	if st.AlertHistory, err = s.scrubAlerts(ctx, "alert_history", "seq", sc); err != nil {
		return st, err
	}
	progress("alerts", st.Alerts+st.AlertHistory)
	if err := s.SetMeta(ctx, metaScrub, strconv.Itoa(ScrubVersion)); err != nil {
		return st, err
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return st, fmt.Errorf("checkpoint: %w", err)
	}
	return st, nil
}

// Vacuum rebuilds the database file so no free page keeps bytes of
// deleted or rewritten rows, then truncates the WAL. It needs free disk
// space about the size of the database, and blocks writers while it runs.
func (s *Store) Vacuum(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	return nil
}

func decodeMap(s string) map[string]string {
	m := map[string]string{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		// Not a flat string map (should not happen): keep nothing.
		return map[string]string{}
	}
	return m
}

// scrubRecords rewrites the attrs and name of spans or events, walking
// the table by primary key in batches.
func (s *Store) scrubRecords(ctx context.Context, table string, sc Scrubber) (int64, error) {
	var changed int64
	k1, k2 := "", ""
	for {
		type row struct{ k1, k2, runtime, name, attrs string }
		var rows *sql.Rows
		var err error
		if table == "spans" {
			rows, err = s.db.QueryContext(ctx, `SELECT trace_id, span_id, runtime, name, attrs FROM spans
				WHERE (trace_id, span_id) > (?, ?) ORDER BY trace_id, span_id LIMIT ?`, k1, k2, scrubBatch)
		} else {
			rows, err = s.db.QueryContext(ctx, `SELECT id, '', runtime, name, attrs FROM events
				WHERE id > ? ORDER BY id LIMIT ?`, k1, scrubBatch)
		}
		if err != nil {
			return changed, fmt.Errorf("scrub %s: %w", table, err)
		}
		var batch []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.k1, &r.k2, &r.runtime, &r.name, &r.attrs); err != nil {
				rows.Close()
				return changed, err
			}
			batch = append(batch, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return changed, err
		}
		if len(batch) == 0 {
			return changed, nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return changed, err
		}
		for _, r := range batch {
			a := decodeMap(r.attrs)
			before := maps.Clone(a)
			sc.Attrs(r.runtime, a)
			name := sc.Name(r.name)
			if maps.Equal(a, before) && name == r.name && r.attrs == jsonMap(a) {
				continue
			}
			var err error
			if table == "spans" {
				_, err = tx.ExecContext(ctx, `UPDATE spans SET name = ?, attrs = ? WHERE trace_id = ? AND span_id = ?`, name, jsonMap(a), r.k1, r.k2)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE events SET name = ?, attrs = ? WHERE id = ?`, name, jsonMap(a), r.k1)
			}
			if err != nil {
				_ = tx.Rollback()
				return changed, fmt.Errorf("scrub %s: %w", table, err)
			}
			changed++
		}
		if err := tx.Commit(); err != nil {
			return changed, err
		}
		last := batch[len(batch)-1]
		k1, k2 = last.k1, last.k2
	}
}

// distinctLabels returns the distinct label sets of a table (few: labels
// are low-cardinality series keys).
func (s *Store) distinctLabels(ctx context.Context, q string) ([]struct{ runtime, labels string }, error) {
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct{ runtime, labels string }
	for rows.Next() {
		var r struct{ runtime, labels string }
		if err := rows.Scan(&r.runtime, &r.labels); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) scrubPointLabels(ctx context.Context, sc Scrubber) (int64, error) {
	sets, err := s.distinctLabels(ctx, `SELECT DISTINCT runtime, labels FROM metric_points`)
	if err != nil {
		return 0, fmt.Errorf("scrub metric_points: %w", err)
	}
	var changed int64
	for _, set := range sets {
		a := decodeMap(set.labels)
		sc.Labels(set.runtime, a)
		if jsonMap(a) == set.labels {
			continue
		}
		r, err := s.db.ExecContext(ctx, `UPDATE metric_points SET labels = ? WHERE runtime = ? AND labels = ?`, jsonMap(a), set.runtime, set.labels)
		if err != nil {
			return changed, fmt.Errorf("scrub metric_points: %w", err)
		}
		n, _ := r.RowsAffected()
		changed += n
	}
	return changed, nil
}

// scrubRollups rewrites rollup labels. Labels are part of a rollup's key,
// so two series that differed only in a dropped label merge into one
// (the same merge the rollup job does).
func (s *Store) scrubRollups(ctx context.Context, sc Scrubber) (int64, error) {
	sets, err := s.distinctLabels(ctx, `SELECT DISTINCT runtime, labels FROM metric_rollups`)
	if err != nil {
		return 0, fmt.Errorf("scrub metric_rollups: %w", err)
	}
	var changed int64
	for _, set := range sets {
		a := decodeMap(set.labels)
		sc.Labels(set.runtime, a)
		nl := jsonMap(a)
		if nl == set.labels {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return changed, err
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO metric_rollups
			(resolution_s, name, runtime, labels, bucket_ns, temporality, count, sum, min, max, last, last_ns)
			SELECT resolution_s, name, runtime, ?, bucket_ns, temporality, count, sum, min, max, last, last_ns
			FROM metric_rollups WHERE runtime = ? AND labels = ?
			ON CONFLICT (resolution_s, name, runtime, labels, bucket_ns) DO UPDATE SET
			  temporality = MAX(temporality, excluded.temporality),
			  count = count + excluded.count, sum = sum + excluded.sum,
			  min = MIN(min, excluded.min), max = MAX(max, excluded.max),
			  last = CASE WHEN excluded.last_ns >= last_ns THEN excluded.last ELSE last END,
			  last_ns = MAX(last_ns, excluded.last_ns)`, nl, set.runtime, set.labels)
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM metric_rollups WHERE runtime = ? AND labels = ?`, set.runtime, set.labels)
		}
		if err != nil {
			_ = tx.Rollback()
			return changed, fmt.Errorf("scrub metric_rollups: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return changed, err
		}
		n, _ := r.RowsAffected()
		changed += n
	}
	return changed, nil
}

// scrubAlerts rewrites alert labels and masks the dropped values in the
// summary (metric alerts quote their labels there).
func (s *Store) scrubAlerts(ctx context.Context, table, key string, sc Scrubber) (int64, error) {
	type row struct {
		key             sql.NullString
		labels, summary string
	}
	all, err := func() ([]row, error) {
		rows, err := s.db.QueryContext(ctx, `SELECT `+key+`, labels, summary FROM `+table)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var all []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.key, &r.labels, &r.summary); err != nil {
				return nil, err
			}
			all = append(all, r)
		}
		return all, rows.Err()
	}()
	if err != nil {
		return 0, fmt.Errorf("scrub %s: %w", table, err)
	}
	var changed int64
	for _, r := range all {
		a := decodeMap(r.labels)
		before := maps.Clone(a)
		sc.AlertLabels(a)
		if jsonMap(a) == r.labels {
			continue
		}
		sum := r.summary
		for k, v := range before {
			if a[k] != v && v != "" {
				sum = strings.ReplaceAll(sum, v, "[redacted]")
			}
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET labels = ?, summary = ? WHERE `+key+` = ?`, jsonMap(a), sum, r.key.String); err != nil {
			return changed, fmt.Errorf("scrub %s: %w", table, err)
		}
		changed++
	}
	return changed, nil
}
