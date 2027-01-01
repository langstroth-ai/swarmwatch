package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var _ store.Maintainer = (*Store)(nil)

func watermarkKey(res time.Duration) string { return fmt.Sprintf("rollup_%d", int64(res/time.Second)) }

func (s *Store) watermark(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, key string) (int64, bool, error) {
	var v int64
	err := q.QueryRowContext(ctx, `SELECT value FROM maintenance_state WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return v, err == nil, err
}

// RollupMetrics implements store.Maintainer.
func (s *Store) RollupMetrics(ctx context.Context, res time.Duration, until time.Time) (int64, error) {
	if res < time.Second {
		return 0, fmt.Errorf("rollup resolution %v below 1s", res)
	}
	step := int64(res)
	end := until.UnixNano() / step * step // complete buckets only
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	key := watermarkKey(res)
	start, ok, err := s.watermark(ctx, tx, key)
	if err != nil {
		return 0, err
	}
	if !ok {
		// First run: start at the oldest raw point's bucket.
		var oldest sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MIN(time_ns) FROM metric_points`).Scan(&oldest); err != nil {
			return 0, err
		}
		if !oldest.Valid {
			return 0, nil // nothing to roll up yet; no watermark either
		}
		start = oldest.Int64 / step * step
	}
	if end <= start {
		return 0, nil
	}
	// rn = 1 marks each bucket's latest sample, whose value is "last".
	r, err := tx.ExecContext(ctx, `INSERT INTO metric_rollups
		(resolution_s, name, runtime, labels, bucket_ns, temporality, count, sum, min, max, last, last_ns)
		SELECT ?, name, runtime, labels, b * ?, MAX(temporality), COUNT(*), SUM(value), MIN(value), MAX(value),
		       MAX(CASE WHEN rn = 1 THEN value END), MAX(time_ns)
		FROM (SELECT name, runtime, labels, temporality, value, time_ns, time_ns / ? AS b,
		             ROW_NUMBER() OVER (PARTITION BY name, runtime, labels, time_ns / ? ORDER BY time_ns DESC) AS rn
		      FROM metric_points WHERE time_ns >= ? AND time_ns < ?)
		GROUP BY name, runtime, labels, b
		ON CONFLICT (resolution_s, name, runtime, labels, bucket_ns) DO UPDATE SET
		  count = count + excluded.count, sum = sum + excluded.sum,
		  min = MIN(min, excluded.min), max = MAX(max, excluded.max),
		  last = CASE WHEN excluded.last_ns >= last_ns THEN excluded.last ELSE last END,
		  last_ns = MAX(last_ns, excluded.last_ns)`,
		int64(res/time.Second), step, step, step, start, end)
	if err != nil {
		return 0, fmt.Errorf("rollup %v: %w", res, err)
	}
	n, _ := r.RowsAffected()
	if _, err := tx.ExecContext(ctx, `INSERT INTO maintenance_state (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, end); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// MetricRollups implements store.Maintainer.
func (s *Store) MetricRollups(ctx context.Context, q store.RollupQuery) ([]store.MetricRollup, error) {
	sqlq := `SELECT name, runtime, labels, bucket_ns, temporality, count, sum, min, max, last
		FROM metric_rollups WHERE resolution_s = ? AND name = ?`
	args := []any{int64(q.Resolution / time.Second), q.Name}
	if !q.From.IsZero() {
		sqlq += ` AND bucket_ns >= ?`
		args = append(args, q.From.UnixNano())
	}
	if !q.To.IsZero() {
		sqlq += ` AND bucket_ns < ?`
		args = append(args, q.To.UnixNano())
	}
	for k, v := range q.Labels {
		sqlq += ` AND json_extract(labels, ?) = ?`
		args = append(args, "$."+jsonPathKey(k), v)
	}
	sqlq += ` ORDER BY bucket_ns, runtime, labels`
	rows, err := s.db.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MetricRollup
	for rows.Next() {
		r := store.MetricRollup{Resolution: q.Resolution}
		var labels string
		var bucket int64
		if err := rows.Scan(&r.Name, &r.Runtime, &labels, &bucket, &r.Temporality, &r.Count, &r.Sum, &r.Min, &r.Max, &r.Last); err != nil {
			return nil, err
		}
		r.Bucket = fromNS(bucket)
		_ = json.Unmarshal([]byte(labels), &r.Labels)
		out = append(out, r)
	}
	return out, rows.Err()
}

// jsonPathKey quotes a label name for a JSON path ("$.\"a.b\"").
func jsonPathKey(k string) string {
	b, _ := json.Marshal(k)
	return string(b)
}

// ligusPrune deletes Ligus exporter rows (migration 0501) whose last
// activity is older than the raw retention, in this order: a stage run goes
// with its workflow run, never while the run is kept. Agents and hosts go
// only once removed from their workspace's roster. The exporter upserts
// whole rows, so a pruned entity it sees change again comes back complete.
var ligusPrune = []string{
	`DELETE FROM ligus_turns WHERE message_id IN
		(SELECT message_id FROM ligus_turns WHERE max(created_ns, completed_ns) < ? LIMIT ?)`,
	`DELETE FROM ligus_proposals WHERE id IN
		(SELECT id FROM ligus_proposals WHERE max(created_ns, decided_ns, applied_ns) < ? LIMIT ?)`,
	`DELETE FROM ligus_workflow_runs WHERE id IN
		(SELECT id FROM ligus_workflow_runs WHERE max(started_ns, updated_ns, ended_ns) < ? LIMIT ?)`,
	`DELETE FROM ligus_stage_runs WHERE (workflow_run_id, node_id) IN
		(SELECT workflow_run_id, node_id FROM ligus_stage_runs s WHERE max(started_ns, status_since_ns, ended_ns) < ?
		 AND NOT EXISTS (SELECT 1 FROM ligus_workflow_runs w WHERE w.id = s.workflow_run_id) LIMIT ?)`,
	`DELETE FROM ligus_edge_hints WHERE (from_run, to_run, kind) IN
		(SELECT from_run, to_run, kind FROM ligus_edge_hints WHERE updated_ns < ? LIMIT ?)`,
	`DELETE FROM ligus_agents WHERE (workspace_id, id) IN
		(SELECT workspace_id, id FROM ligus_agents WHERE removed = 1 AND updated_ns < ? LIMIT ?)`,
	`DELETE FROM ligus_hosts WHERE (workspace_id, id) IN
		(SELECT workspace_id, id FROM ligus_hosts WHERE removed = 1 AND max(updated_ns, last_seen_ns) < ? LIMIT ?)`,
}

// Prune implements store.Maintainer.
func (s *Store) Prune(ctx context.Context, p store.RetentionPolicy, now time.Time) (store.PruneResult, error) {
	var res store.PruneResult
	batch := p.MaxBatch
	if batch <= 0 {
		batch = 5000
	}
	del := func(dst *int64, query string, before int64) error {
		for {
			r, err := s.db.ExecContext(ctx, query, before, batch)
			if err != nil {
				return err
			}
			n, _ := r.RowsAffected()
			*dst += n
			if n < int64(batch) {
				return nil
			}
		}
	}
	if p.Raw > 0 {
		before := now.Add(-p.Raw).UnixNano()
		if err := del(&res.Spans, `DELETE FROM spans WHERE (trace_id, span_id) IN
			(SELECT trace_id, span_id FROM spans WHERE start_ns < ? LIMIT ?)`, before); err != nil {
			return res, fmt.Errorf("prune spans: %w", err)
		}
		if err := del(&res.Events, `DELETE FROM events WHERE id IN
			(SELECT id FROM events WHERE time_ns < ? LIMIT ?)`, before); err != nil {
			return res, fmt.Errorf("prune events: %w", err)
		}
		// Never drop raw points that are not in the hourly rollups yet.
		wm, _, err := s.watermark(ctx, s.db, watermarkKey(store.RollupHour))
		if err != nil {
			return res, err
		}
		if err := del(&res.MetricPoints, `DELETE FROM metric_points WHERE rowid IN
			(SELECT rowid FROM metric_points WHERE time_ns < ? LIMIT ?)`, min(before, wm)); err != nil {
			return res, fmt.Errorf("prune metric points: %w", err)
		}
		for _, q := range ligusPrune {
			if err := del(&res.Ligus, q, before); err != nil {
				return res, fmt.Errorf("prune ligus rows: %w", err)
			}
		}
	}
	for _, r := range []struct {
		keep time.Duration
		res  time.Duration
		dst  *int64
	}{{p.Minute, store.RollupMinute, &res.MinuteRollups}, {p.Hour, store.RollupHour, &res.HourRollups}} {
		if r.keep <= 0 {
			continue
		}
		q := fmt.Sprintf(`DELETE FROM metric_rollups WHERE (resolution_s, name, runtime, labels, bucket_ns) IN
			(SELECT resolution_s, name, runtime, labels, bucket_ns FROM metric_rollups
			 WHERE resolution_s = %d AND bucket_ns < ? LIMIT ?)`, int64(r.res/time.Second))
		if err := del(r.dst, q, now.Add(-r.keep).UnixNano()); err != nil {
			return res, fmt.Errorf("prune rollups: %w", err)
		}
	}
	return res, nil
}
