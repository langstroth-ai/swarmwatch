package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Aggregates for /metrics and alert rules, and alert persistence
// (migration 0601, PLAN.md WS6).

var (
	_ store.MetricsStore = (*Store)(nil)
	_ store.AlertStore   = (*Store)(nil)
)

// TurnCounts implements store.MetricsStore. The agent is the owning run's
// name when the span has been assembled into a run, else the span's own.
func (s *Store) TurnCounts(ctx context.Context, since time.Time) ([]store.TurnCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sp.runtime, COALESCE(NULLIF(r.agent_name, ''), sp.agent_name),
		CASE WHEN sp.outcome = '' AND sp.status_error = 1 THEN 'error' ELSE sp.outcome END AS oc, COUNT(*)
		FROM spans sp LEFT JOIN runs r ON r.id = sp.run_id
		WHERE sp.kind = ? AND sp.start_ns >= ?
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, string(model.KindInvokeAgent), ns(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.TurnCount
	for rows.Next() {
		var c store.TurnCount
		var oc string
		if err := rows.Scan(&c.Runtime, &c.Agent, &oc, &c.Turns); err != nil {
			return nil, err
		}
		c.Outcome = model.Outcome(oc)
		out = append(out, c)
	}
	return out, rows.Err()
}

// RunTotals implements store.MetricsStore.
func (s *Store) RunTotals(ctx context.Context) ([]store.RunTotal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT runtime, agent_name, status, COUNT(*), SUM(parent_id = ''), SUM(turns), SUM(tool_calls),
		SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_write_tokens), SUM(reasoning_tokens), SUM(cost_usd)
		FROM runs GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.RunTotal
	for rows.Next() {
		var t store.RunTotal
		u := &t.Usage
		if err := rows.Scan(&t.Runtime, &t.Agent, &t.Status, &t.Runs, &t.Roots, &t.Turns, &t.ToolCalls, &u.InputTokens,
			&u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.ReasoningTokens, &u.CostUSD); err != nil {
			return nil, err
		}
		u.Reported = u.Total() > 0
		out = append(out, t)
	}
	return out, rows.Err()
}

// ActiveTrees implements store.MetricsStore.
func (s *Store) ActiveTrees(ctx context.Context, since time.Time) ([]model.Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runCols+` FROM runs
		WHERE root_id IN (SELECT DISTINCT root_id FROM runs WHERE end_ns >= ?) ORDER BY root_id, start_ns, id LIMIT 100000`, ns(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CostTotals implements store.MetricsStore.
func (s *Store) CostTotals(ctx context.Context, since time.Time) ([]store.CostTotal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT billing_model, SUM(amount_usd) FROM cost_records c
		WHERE start_ns >= ? AND NOT EXISTS (SELECT 1 FROM cost_records n WHERE n.corrects = c.id)
		GROUP BY 1 ORDER BY 1`, ns(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.CostTotal
	for rows.Next() {
		var c store.CostTotal
		var bm string
		if err := rows.Scan(&bm, &c.AmountUSD); err != nil {
			return nil, err
		}
		c.BillingModel = model.BillingModel(bm)
		out = append(out, c)
	}
	return out, rows.Err()
}

// MetricPoints implements store.MetricsStore.
func (s *Store) MetricPoints(ctx context.Context, q store.MetricQuery) ([]model.MetricPoint, error) {
	query := `SELECT name, runtime, time_ns, value, temporality, labels FROM metric_points WHERE time_ns >= ?`
	args := []any{ns(q.Since)}
	if q.Name != "" {
		query += ` AND name = ?`
		args = append(args, q.Name)
	}
	if q.Runtime != "" {
		query += ` AND runtime = ?`
		args = append(args, q.Runtime)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200000
	}
	query += ` ORDER BY time_ns LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.MetricPoint
	for rows.Next() {
		var p model.MetricPoint
		var t int64
		var labels string
		if err := rows.Scan(&p.Name, &p.Runtime, &t, &p.Value, &p.Temporality, &labels); err != nil {
			return nil, err
		}
		p.Time = fromNS(t)
		_ = json.Unmarshal([]byte(labels), &p.Labels)
		out = append(out, p)
	}
	return out, rows.Err()
}

// SaveAlerts implements store.AlertStore.
func (s *Store) SaveAlerts(ctx context.Context, upsert []store.Alert, drop []string, history []store.AlertTransition) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, a := range upsert {
		if _, err := tx.ExecContext(ctx, `INSERT INTO alerts (id, rule, severity, labels, state, value, threshold, summary, since_ns,
			fired_ns, resolved_ns, last_eval_ns) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET severity=excluded.severity, labels=excluded.labels, state=excluded.state,
			value=excluded.value, threshold=excluded.threshold, summary=excluded.summary, since_ns=excluded.since_ns,
			fired_ns=excluded.fired_ns, resolved_ns=excluded.resolved_ns, last_eval_ns=excluded.last_eval_ns`,
			a.ID, a.Rule, a.Severity, jsonMap(a.Labels), string(a.State), a.Value, a.Threshold, a.Summary, ns(a.Since),
			ns(a.FiredAt), ns(a.Resolved), ns(a.LastEval)); err != nil {
			return fmt.Errorf("alert %s: %w", a.ID, err)
		}
	}
	for _, id := range drop {
		if _, err := tx.ExecContext(ctx, `DELETE FROM alerts WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, h := range history {
		if _, err := tx.ExecContext(ctx, `INSERT INTO alert_history (alert_id, rule, severity, labels, state, value, summary, at_ns)
			VALUES (?,?,?,?,?,?,?,?)`, h.AlertID, h.Rule, h.Severity, jsonMap(h.Labels), string(h.State), h.Value, h.Summary,
			ns(h.At)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Alerts implements store.AlertStore.
func (s *Store) Alerts(ctx context.Context, includeResolved bool) ([]store.Alert, error) {
	q := `SELECT id, rule, severity, labels, state, value, threshold, summary, since_ns, fired_ns, resolved_ns, last_eval_ns FROM alerts`
	if !includeResolved {
		q += ` WHERE state != 'resolved'`
	}
	q += ` ORDER BY CASE state WHEN 'firing' THEN 0 WHEN 'pending' THEN 1 ELSE 2 END, since_ns DESC, id`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.Alert{}
	for rows.Next() {
		var a store.Alert
		var labels, state string
		var since, fired, resolved, eval int64
		if err := rows.Scan(&a.ID, &a.Rule, &a.Severity, &labels, &state, &a.Value, &a.Threshold, &a.Summary, &since, &fired,
			&resolved, &eval); err != nil {
			return nil, err
		}
		a.State = store.AlertState(state)
		a.Since, a.FiredAt, a.Resolved, a.LastEval = fromNS(since), fromNS(fired), fromNS(resolved), fromNS(eval)
		_ = json.Unmarshal([]byte(labels), &a.Labels)
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlertHistory implements store.AlertStore.
func (s *Store) AlertHistory(ctx context.Context, limit int) ([]store.AlertTransition, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT alert_id, rule, severity, labels, state, value, summary, at_ns FROM alert_history
		ORDER BY seq DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.AlertTransition{}
	for rows.Next() {
		var h store.AlertTransition
		var labels, state string
		var at int64
		if err := rows.Scan(&h.AlertID, &h.Rule, &h.Severity, &labels, &state, &h.Value, &h.Summary, &at); err != nil {
			return nil, err
		}
		h.State, h.At = store.AlertState(state), fromNS(at)
		_ = json.Unmarshal([]byte(labels), &h.Labels)
		out = append(out, h)
	}
	return out, rows.Err()
}
