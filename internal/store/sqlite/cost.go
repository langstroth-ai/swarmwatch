package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var _ store.Cost = (*Store)(nil)

const ledgerCols = `id, subject_kind, subject_id, billing_model, quantity, unit, rate, amount_usd, confidence, source, start_ns, end_ns,
	corrects, created_at_ns, billing_account_id, ledger_key, runtime, session_id, run_id, turn_id, model, agent_name, host, bucket,
	api_equiv_usd, runtime_estimate_usd, has_estimate, plan_units, plan_unit, kwh,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens`

// AppendLedger implements store.Cost.
func (s *Store) AppendLedger(ctx context.Context, recs []model.CostRecord) (int, error) {
	if len(recs) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	st, err := tx.PrepareContext(ctx, `INSERT INTO cost_records (`+ledgerCols+`)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (id) DO NOTHING`)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	now := time.Now().UnixNano()
	n := 0
	for _, c := range recs {
		u := c.Tokens
		res, err := st.ExecContext(ctx, c.ID, c.SubjectKind, c.SubjectID, string(c.BillingModel), c.Quantity, c.Unit, c.Rate,
			c.AmountUSD, c.Confidence, c.Source, ns(c.Start), ns(c.End), c.Corrects, now, c.BillingAccountID, c.LedgerKey,
			c.Runtime, c.SessionID, c.RunID, c.TurnID, c.Model, c.AgentName, c.Host, c.Bucket, c.APIEquivUSD,
			c.RuntimeEstimateUSD, b2i(c.HasEstimate), c.PlanUnits, c.PlanUnit, c.KWh,
			u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens)
		if err != nil {
			return n, fmt.Errorf("append ledger %s: %w", c.ID, err)
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, tx.Commit()
}

func scanLedger(rows *sql.Rows) ([]model.CostRecord, error) {
	defer rows.Close()
	var out []model.CostRecord
	for rows.Next() {
		var c model.CostRecord
		var bm string
		var start, end, created int64
		var est int
		u := &c.Tokens
		if err := rows.Scan(&c.ID, &c.SubjectKind, &c.SubjectID, &bm, &c.Quantity, &c.Unit, &c.Rate, &c.AmountUSD, &c.Confidence,
			&c.Source, &start, &end, &c.Corrects, &created, &c.BillingAccountID, &c.LedgerKey, &c.Runtime, &c.SessionID, &c.RunID,
			&c.TurnID, &c.Model, &c.AgentName, &c.Host, &c.Bucket, &c.APIEquivUSD, &c.RuntimeEstimateUSD, &est, &c.PlanUnits,
			&c.PlanUnit, &c.KWh, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.ReasoningTokens); err != nil {
			return nil, err
		}
		c.BillingModel, c.Start, c.End, c.HasEstimate = model.BillingModel(bm), fromNS(start), fromNS(end), est == 1
		u.Reported = u.Total() > 0
		out = append(out, c)
	}
	return out, rows.Err()
}

// EffectiveLedger implements store.Cost.
func (s *Store) EffectiveLedger(ctx context.Context, f store.LedgerFilter) ([]model.CostRecord, error) {
	q := `SELECT ` + ledgerCols + ` FROM cost_records c WHERE NOT EXISTS
		(SELECT 1 FROM cost_records x WHERE x.corrects = c.id AND x.corrects != '')`
	var args []any
	add := func(cond string, v any) {
		q += ` AND ` + cond
		args = append(args, v)
	}
	if f.Runtime != "" {
		add(`c.runtime = ?`, f.Runtime)
	}
	if f.SessionID != "" {
		add(`c.session_id = ?`, f.SessionID)
	}
	if f.Host != "" {
		add(`c.host = ?`, f.Host)
	}
	if f.RunID != "" {
		add(`c.run_id = ?`, f.RunID)
	}
	if f.BillingModel != "" {
		add(`c.billing_model = ?`, string(f.BillingModel))
	}
	if f.Bucket != nil {
		add(`c.bucket = ?`, *f.Bucket)
	}
	if !f.To.IsZero() {
		add(`c.start_ns < ?`, f.To.UnixNano())
	}
	if !f.From.IsZero() {
		add(`c.end_ns >= ?`, f.From.UnixNano())
	}
	q += ` ORDER BY c.start_ns, c.id`
	if f.Limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return scanLedger(rows)
}

// LedgerHistory implements store.Cost.
func (s *Store) LedgerHistory(ctx context.Context, key string) ([]model.CostRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ledgerCols+` FROM cost_records WHERE ledger_key = ? ORDER BY created_at_ns, id`, key)
	if err != nil {
		return nil, err
	}
	return scanLedger(rows)
}

// SessionRunTags implements store.Cost.
func (s *Store) SessionRunTags(ctx context.Context, ref store.SessionRef) (map[string]string, map[string]string, error) {
	spanRun, eventRun := map[string]string{}, map[string]string{}
	rows, err := s.db.QueryContext(ctx, `SELECT trace_id, span_id, run_id FROM spans WHERE runtime = ? AND session_id = ? AND run_id != ''`,
		ref.Runtime, ref.SessionID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t, sp, r string
		if err := rows.Scan(&t, &sp, &r); err != nil {
			return nil, nil, err
		}
		spanRun[t+"/"+sp] = r
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	erows, err := s.db.QueryContext(ctx, `SELECT id, run_id FROM events WHERE runtime = ? AND session_id = ? AND run_id != ''`,
		ref.Runtime, ref.SessionID)
	if err != nil {
		return nil, nil, err
	}
	defer erows.Close()
	for erows.Next() {
		var id, r string
		if err := erows.Scan(&id, &r); err != nil {
			return nil, nil, err
		}
		eventRun[id] = r
	}
	return spanRun, eventRun, erows.Err()
}

// SessionRefs implements store.Cost.
func (s *Store) SessionRefs(ctx context.Context, since time.Time) ([]store.SessionRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT runtime, session_id FROM runs WHERE end_ns >= ? ORDER BY runtime, session_id`, ns(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.SessionRef
	for rows.Next() {
		var r store.SessionRef
		if err := rows.Scan(&r.Runtime, &r.SessionID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunIndex implements store.Cost.
func (s *Store) RunIndex(ctx context.Context, ids []string) (map[string]model.Run, error) {
	out := make(map[string]model.Run, len(ids))
	const chunk = 500
	for i := 0; i < len(ids); i += chunk {
		if err := s.runChunk(ctx, ids[i:min(i+chunk, len(ids))], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) runChunk(ctx context.Context, ids []string, out map[string]model.Run) error {
	args := make([]any, len(ids))
	for j, id := range ids {
		args[j] = id
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runCols+` FROM runs WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return err
		}
		out[r.ID] = r
	}
	return rows.Err()
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// MetricPointsRange implements store.Cost.
func (s *Store) MetricPointsRange(ctx context.Context, names []string, from, to time.Time) ([]model.MetricPoint, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(names)+2)
	for _, n := range names {
		args = append(args, n)
	}
	args = append(args, ns(from), ns(to))
	rows, err := s.db.QueryContext(ctx, `SELECT name, runtime, time_ns, value, temporality, labels FROM metric_points
		WHERE name IN (`+placeholders(len(names))+`) AND time_ns >= ? AND time_ns < ? ORDER BY time_ns`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.MetricPoint
	for rows.Next() {
		var m model.MetricPoint
		var t int64
		var labels string
		if err := rows.Scan(&m.Name, &m.Runtime, &t, &m.Value, &m.Temporality, &labels); err != nil {
			return nil, err
		}
		m.Time = fromNS(t)
		_ = json.Unmarshal([]byte(labels), &m.Labels)
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeclareBillingAccount implements store.Cost.
func (s *Store) DeclareBillingAccount(ctx context.Context, a model.BillingAccount, at time.Time) error {
	if a.ID == "" {
		return errors.New("declare billing account: id required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := ns(at)
	kind := string(a.Kind)
	if kind == "" {
		kind = string(model.BillingKindUnknown)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO billing_accounts (id, provider, kind, label, plan, price_source, first_seen_ns, last_seen_ns)
		VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET
		  provider     = CASE WHEN excluded.provider != '' THEN excluded.provider ELSE provider END,
		  kind         = CASE WHEN excluded.kind != 'unknown' THEN excluded.kind ELSE kind END,
		  label        = CASE WHEN excluded.label != '' THEN excluded.label ELSE label END,
		  plan         = CASE WHEN excluded.plan != '' THEN excluded.plan ELSE plan END,
		  price_source = CASE WHEN excluded.price_source != '' THEN excluded.price_source ELSE price_source END`,
		a.ID, a.Provider, kind, a.Label, a.Plan, a.PriceSource, t, t); err != nil {
		return fmt.Errorf("declare billing account: %w", err)
	}
	for _, id := range a.Identifiers {
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_account_identifiers
			(identifier_hash, account_id, identifier_type, key_version, first_seen_ns) VALUES (?,?,?,?,?)
			ON CONFLICT (identifier_hash) DO NOTHING`, id.Hash, a.ID, id.Type, id.KeyVersion, t); err != nil {
			return fmt.Errorf("declare billing identifier: %w", err)
		}
	}
	return tx.Commit()
}

// UpdateBillingAccount implements store.Cost.
func (s *Store) UpdateBillingAccount(ctx context.Context, id string, p store.BillingAccountPatch) error {
	var sets []string
	var args []any
	if p.Label != nil {
		sets, args = append(sets, "label = ?"), append(args, *p.Label)
	}
	if p.Kind != nil {
		sets, args = append(sets, "kind = ?"), append(args, string(*p.Kind))
	}
	if p.Plan != nil {
		sets, args = append(sets, "plan = ?"), append(args, *p.Plan)
	}
	if p.PriceSource != nil {
		sets, args = append(sets, "price_source = ?"), append(args, *p.PriceSource)
	}
	if len(sets) == 0 {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_accounts WHERE id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	res, err := s.db.ExecContext(ctx, `UPDATE billing_accounts SET `+strings.Join(sets, ", ")+` WHERE id = ?`, append(args, id)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// MergeBillingAccount implements store.Cost.
func (s *Store) MergeBillingAccount(ctx context.Context, from, into string) error {
	if from == into {
		return errors.New("merge: an account cannot be merged into itself")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Follow into's own merge chain so chains stay one hop and acyclic.
	target := into
	for range 32 {
		var next string
		err := tx.QueryRowContext(ctx, `SELECT merged_into FROM billing_accounts WHERE id = ?`, target).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if next == "" {
			break
		}
		target = next
	}
	if target == from {
		return errors.New("merge: would create a cycle")
	}
	res, err := tx.ExecContext(ctx, `UPDATE billing_accounts SET merged_into = ? WHERE id = ?`, target, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	// Re-point accounts previously merged into from.
	if _, err := tx.ExecContext(ctx, `UPDATE billing_accounts SET merged_into = ? WHERE merged_into = ?`, target, from); err != nil {
		return err
	}
	return tx.Commit()
}

// AppendPlanSamples implements store.Cost.
func (s *Store) AppendPlanSamples(ctx context.Context, samples []store.PlanSample) error {
	if len(samples) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range samples {
		if _, err := tx.ExecContext(ctx, `INSERT INTO plan_window_samples
			(time_ns, source, runtime, session_id, account_id, window, used_ratio, resets_at_ns) VALUES (?,?,?,?,?,?,?,?)
			ON CONFLICT DO NOTHING`, ns(p.Time), p.Source, p.Runtime, p.SessionID, p.AccountID, p.Window, p.UsedRatio, ns(p.ResetsAt)); err != nil {
			return fmt.Errorf("plan sample: %w", err)
		}
	}
	return tx.Commit()
}

// PlanSamples implements store.Cost.
func (s *Store) PlanSamples(ctx context.Context, from, to time.Time) ([]store.PlanSample, error) {
	q := `SELECT time_ns, source, runtime, session_id, account_id, window, used_ratio, resets_at_ns FROM plan_window_samples WHERE time_ns >= ?`
	args := []any{ns(from)}
	if !to.IsZero() {
		q += ` AND time_ns < ?`
		args = append(args, ns(to))
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY time_ns`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.PlanSample
	for rows.Next() {
		var p store.PlanSample
		var t, r int64
		if err := rows.Scan(&t, &p.Source, &p.Runtime, &p.SessionID, &p.AccountID, &p.Window, &p.UsedRatio, &r); err != nil {
			return nil, err
		}
		p.Time, p.ResetsAt = fromNS(t), fromNS(r)
		out = append(out, p)
	}
	return out, rows.Err()
}

// CostCenterRules implements store.Cost.
func (s *Store) CostCenterRules(ctx context.Context) ([]store.CostCenterRule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT match_kind, match_value, cost_center FROM cost_center_rules ORDER BY cost_center, match_kind, match_value`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.CostCenterRule{}
	for rows.Next() {
		var r store.CostCenterRule
		if err := rows.Scan(&r.Kind, &r.Value, &r.CostCenter); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetCostCenterRule implements store.Cost.
func (s *Store) SetCostCenterRule(ctx context.Context, r store.CostCenterRule) error {
	switch r.Kind {
	case store.CostCenterByAccount, store.CostCenterByAgent, store.CostCenterByHost:
	default:
		return fmt.Errorf("cost centre rule: unknown kind %q", r.Kind)
	}
	if r.Value == "" {
		return errors.New("cost centre rule: value required")
	}
	if r.CostCenter == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM cost_center_rules WHERE match_kind = ? AND match_value = ?`, r.Kind, r.Value)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO cost_center_rules (match_kind, match_value, cost_center) VALUES (?,?,?)
		ON CONFLICT (match_kind, match_value) DO UPDATE SET cost_center = excluded.cost_center`, r.Kind, r.Value, r.CostCenter)
	return err
}

// LedgerCursor implements store.Cost.
func (s *Store) LedgerCursor(ctx context.Context, name string) (time.Time, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `SELECT value_ns FROM ledger_cursors WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return fromNS(v), err
}

// SetLedgerCursor implements store.Cost.
func (s *Store) SetLedgerCursor(ctx context.Context, name string, t time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO ledger_cursors (name, value_ns) VALUES (?,?)
		ON CONFLICT (name) DO UPDATE SET value_ns = excluded.value_ns`, name, ns(t))
	return err
}
