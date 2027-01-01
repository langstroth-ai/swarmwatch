package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var _ store.SmokerStore = (*Store)(nil)

// AddSmokerWindow implements store.SmokerStore.
func (s *Store) AddSmokerWindow(ctx context.Context, w store.SmokerWindow, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO smoker_windows (id, hosts, endpoints, rules, reason, start_ns, expires_ns)
		VALUES (?,?,?,?,?,?,?)`, w.ID, jsonList(w.Hosts), jsonList(w.Endpoints), jsonList(w.Rules), w.Reason, ns(w.Start),
		ns(w.Expires)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO smoker_audit (window_id, action, detail, at_ns) VALUES (?, 'created', ?, ?)`,
		w.ID, w.Reason, ns(at)); err != nil {
		return err
	}
	return tx.Commit()
}

// EndSmokerWindow implements store.SmokerStore.
func (s *Store) EndSmokerWindow(ctx context.Context, id string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE smoker_windows SET ended_ns = ? WHERE id = ? AND ended_ns = 0 AND expires_ns > ?`,
		ns(at), id, ns(at))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO smoker_audit (window_id, action, at_ns) VALUES (?, 'ended', ?)`, id, ns(at)); err != nil {
		return err
	}
	return tx.Commit()
}

// SmokerWindows implements store.SmokerStore.
func (s *Store) SmokerWindows(ctx context.Context, since time.Time) ([]store.SmokerWindow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, hosts, endpoints, rules, reason, start_ns, expires_ns, ended_ns FROM smoker_windows
		WHERE expires_ns >= ? OR ended_ns >= ? ORDER BY start_ns, id`, ns(since), ns(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.SmokerWindow
	for rows.Next() {
		var w store.SmokerWindow
		var hosts, eps, rules string
		var start, exp, ended int64
		if err := rows.Scan(&w.ID, &hosts, &eps, &rules, &w.Reason, &start, &exp, &ended); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(hosts), &w.Hosts)
		_ = json.Unmarshal([]byte(eps), &w.Endpoints)
		_ = json.Unmarshal([]byte(rules), &w.Rules)
		w.Start, w.Expires, w.Ended = fromNS(start), fromNS(exp), fromNS(ended)
		out = append(out, w)
	}
	return out, rows.Err()
}

// LogSmokerExpiries implements store.SmokerStore.
func (s *Store) LogSmokerExpiries(ctx context.Context, now time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rs, err := dueSmokerWindows(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range rs {
		if _, err := tx.ExecContext(ctx, `UPDATE smoker_windows SET expiry_logged = 1 WHERE id = ?`, r.id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO smoker_audit (window_id, action, at_ns) VALUES (?, 'expired', ?)`, r.id, r.exp); err != nil {
			return nil, err
		}
		ids = append(ids, r.id)
	}
	return ids, tx.Commit()
}

type dueWindow struct {
	id  string
	exp int64
}

func dueSmokerWindows(ctx context.Context, tx *sql.Tx, now time.Time) ([]dueWindow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, expires_ns FROM smoker_windows WHERE expiry_logged = 0 AND ended_ns = 0 AND expires_ns <= ?
		ORDER BY expires_ns, id`, ns(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rs []dueWindow
	for rows.Next() {
		var r dueWindow
		if err := rows.Scan(&r.id, &r.exp); err != nil {
			return nil, err
		}
		rs = append(rs, r)
	}
	return rs, rows.Err()
}

// AppendSmokerAudit implements store.SmokerStore.
func (s *Store) AppendSmokerAudit(ctx context.Context, es []store.SmokerAudit) error {
	for _, e := range es {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO smoker_audit (window_id, action, alert_id, rule, detail, at_ns) VALUES (?,?,?,?,?,?)`,
			e.WindowID, e.Action, e.AlertID, e.Rule, e.Detail, ns(e.At)); err != nil {
			return err
		}
	}
	return nil
}

// SmokerAuditLog implements store.SmokerStore.
func (s *Store) SmokerAuditLog(ctx context.Context, limit int) ([]store.SmokerAudit, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `SELECT window_id, action, alert_id, rule, detail, at_ns FROM smoker_audit
		ORDER BY at_ns DESC, seq DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.SmokerAudit
	for rows.Next() {
		var e store.SmokerAudit
		var at int64
		if err := rows.Scan(&e.WindowID, &e.Action, &e.AlertID, &e.Rule, &e.Detail, &at); err != nil {
			return nil, err
		}
		e.At = fromNS(at)
		out = append(out, e)
	}
	return out, rows.Err()
}
