package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Calibration & claims (migration 0701, PLAN.md WS7).

var _ store.CalibrationStore = (*Store)(nil)

func jsonList(v []string) string {
	if len(v) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// AppendSelfReports implements store.CalibrationStore.
func (s *Store) AppendSelfReports(ctx context.Context, rs []store.SelfReport) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rs {
		var conf any
		if r.Confidence != nil {
			conf = *r.Confidence
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO self_reports (id, subject_kind, subject_id, agent, model, task_type, runtime,
			session_id, confidence, estimate_s, source, origin, time_ns) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (id) DO NOTHING`,
			r.ID, r.SubjectKind, r.SubjectID, r.Agent, r.Model, r.TaskType, r.Runtime, r.SessionID, conf, r.EstimateS, r.Source,
			r.Origin, ns(r.Time)); err != nil {
			return fmt.Errorf("self report %s: %w", r.ID, err)
		}
	}
	return tx.Commit()
}

// AppendOutcomes implements store.CalibrationStore.
func (s *Store) AppendOutcomes(ctx context.Context, os []store.Outcome) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, o := range os {
		if _, err := tx.ExecContext(ctx, `INSERT INTO outcomes (id, subject_kind, subject_id, kind, success, value, actual_s, source,
			time_ns, linked, judge_model, judge_prompt_version, human_graded) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`,
			o.ID, o.SubjectKind, o.SubjectID, o.Kind, b2i(o.Success), o.Value, o.ActualS, o.Source, ns(o.Time), jsonList(o.Linked),
			o.JudgeModel, o.JudgePromptVersion, b2i(o.HumanGraded)); err != nil {
			return fmt.Errorf("outcome %s: %w", o.ID, err)
		}
	}
	return tx.Commit()
}

// AppendClaims implements store.CalibrationStore.
func (s *Store) AppendClaims(ctx context.Context, cs []store.Claim) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range cs {
		res, _ := json.Marshal(c.Results)
		if c.Results == nil {
			res = []byte("[]")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO claims (id, subject_kind, subject_id, agent, model, task_type, runtime, session_id,
			kind, targets, origin, time_ns, state, results, checked_ns) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`,
			c.ID, c.SubjectKind, c.SubjectID, c.Agent, c.Model, c.TaskType, c.Runtime, c.SessionID, c.Kind, jsonList(c.Targets),
			c.Origin, ns(c.Time), c.State, string(res), ns(c.CheckedAt)); err != nil {
			return fmt.Errorf("claim %s: %w", c.ID, err)
		}
	}
	return tx.Commit()
}

// SetClaimVerdicts implements store.CalibrationStore.
func (s *Store) SetClaimVerdicts(ctx context.Context, cs []store.Claim) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range cs {
		res, _ := json.Marshal(c.Results)
		if c.Results == nil {
			res = []byte("[]")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE claims SET state = ?, results = ?, checked_ns = ? WHERE id = ?`,
			c.State, string(res), ns(c.CheckedAt), c.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Claims implements store.CalibrationStore.
func (s *Store) Claims(ctx context.Context, f store.ClaimFilter) ([]store.Claim, error) {
	q := `SELECT id, subject_kind, subject_id, agent, model, task_type, runtime, session_id, kind, targets, origin, time_ns, state,
		results, checked_ns FROM claims WHERE time_ns >= ?`
	args := []any{ns(f.Since)}
	if f.Agent != "" {
		q += ` AND agent = ?`
		args = append(args, f.Agent)
	}
	if f.State != "" {
		q += ` AND state = ?`
		args = append(args, f.State)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 10000
	}
	q += ` ORDER BY time_ns, id LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.Claim{}
	for rows.Next() {
		var c store.Claim
		var targets, results string
		var t, checked int64
		if err := rows.Scan(&c.ID, &c.SubjectKind, &c.SubjectID, &c.Agent, &c.Model, &c.TaskType, &c.Runtime, &c.SessionID, &c.Kind,
			&targets, &c.Origin, &t, &c.State, &results, &checked); err != nil {
			return nil, err
		}
		c.Time, c.CheckedAt = fromNS(t), fromNS(checked)
		_ = json.Unmarshal([]byte(targets), &c.Targets)
		_ = json.Unmarshal([]byte(results), &c.Results)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Calibration implements store.CalibrationStore.
func (s *Store) Calibration(ctx context.Context, f store.CalibrationFilter) ([]store.CalibrationRow, error) {
	q := `SELECT r.id, r.subject_kind, r.subject_id, r.agent, r.model, r.task_type, r.runtime, r.session_id, r.confidence, r.estimate_s,
		r.source, r.origin, r.time_ns,
		o.id, o.kind, o.success, o.value, o.actual_s, o.source, o.time_ns, o.linked, o.judge_model, o.judge_prompt_version, o.human_graded
		FROM self_reports r LEFT JOIN outcomes o ON o.subject_kind = r.subject_kind AND o.subject_id = r.subject_id
		WHERE r.time_ns >= ?`
	args := []any{ns(f.Since)}
	for _, c := range []struct{ col, v string }{{"r.agent", f.Agent}, {"r.model", f.Model}, {"r.task_type", f.TaskType}, {"r.source", f.Source}} {
		if c.v != "" {
			q += ` AND ` + c.col + ` = ?`
			args = append(args, c.v)
		}
	}
	q += ` ORDER BY r.time_ns, r.id, o.time_ns, o.id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.CalibrationRow
	idx := map[string]int{}
	for rows.Next() {
		var r store.SelfReport
		var conf sql.NullFloat64
		var t int64
		var oid, okind, osrc, olinked, ojm, ojp sql.NullString
		var osucc, ohuman, ot sql.NullInt64
		var oval, oact sql.NullFloat64
		if err := rows.Scan(&r.ID, &r.SubjectKind, &r.SubjectID, &r.Agent, &r.Model, &r.TaskType, &r.Runtime, &r.SessionID, &conf,
			&r.EstimateS, &r.Source, &r.Origin, &t, &oid, &okind, &osucc, &oval, &oact, &osrc, &ot, &olinked, &ojm, &ojp, &ohuman); err != nil {
			return nil, err
		}
		i, ok := idx[r.ID]
		if !ok {
			r.Time = fromNS(t)
			if conf.Valid {
				v := conf.Float64
				r.Confidence = &v
			}
			idx[r.ID] = len(out)
			i = len(out)
			out = append(out, store.CalibrationRow{Report: r, Outcomes: []store.Outcome{}})
		}
		if oid.Valid {
			o := store.Outcome{ID: oid.String, SubjectKind: r.SubjectKind, SubjectID: r.SubjectID, Kind: okind.String,
				Success: osucc.Int64 == 1, Value: oval.Float64, ActualS: oact.Float64, Source: osrc.String,
				Time: fromNS(ot.Int64), JudgeModel: ojm.String, JudgePromptVersion: ojp.String, HumanGraded: ohuman.Int64 == 1}
			_ = json.Unmarshal([]byte(olinked.String), &o.Linked)
			out[i].Outcomes = append(out[i].Outcomes, o)
		}
	}
	return out, rows.Err()
}

// Facts implements store.CalibrationStore.
func (s *Store) Facts(ctx context.Context, since time.Time) ([]store.Fact, map[string]bool, error) {
	covered := map[string]bool{}
	for kind, pattern := range map[string]string{store.FactProposal: "swarmwatch.proposal.%", store.FactCI: store.EventCIResult,
		store.FactCommit: store.EventCommit} {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE name LIKE ?)`, pattern).Scan(&n); err != nil {
			return nil, nil, err
		}
		covered[kind] = n == 1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name, time_ns,
		COALESCE(json_extract(attrs, '$."`+store.AttrProposalID+`"'), ''),
		COALESCE(json_extract(attrs, '$."`+store.AttrProposalStatus+`"'), ''),
		COALESCE(json_extract(attrs, '$."`+store.AttrCISubject+`"'), ''),
		COALESCE(json_extract(attrs, '$."`+store.AttrCIStatus+`"'), ''),
		COALESCE(json_extract(attrs, '$."`+store.AttrCommit+`"'), '')
		FROM events WHERE name IN (?,?,?,?) AND time_ns >= ? ORDER BY time_ns`,
		store.EventProposalDecided, store.EventProposalApplied, store.EventCIResult, store.EventCommit, ns(since))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []store.Fact
	for rows.Next() {
		var name, pid, pst, cis, cist, commit string
		var t int64
		if err := rows.Scan(&name, &t, &pid, &pst, &cis, &cist, &commit); err != nil {
			return nil, nil, err
		}
		f := store.Fact{Time: fromNS(t)}
		switch name {
		case store.EventProposalDecided:
			f.Kind, f.Subject, f.Status = store.FactProposal, pid, pst
		case store.EventProposalApplied:
			f.Kind, f.Subject, f.Status = store.FactProposal, pid, "applied"
		case store.EventCIResult:
			f.Kind, f.Subject, f.Status = store.FactCI, cis, cist
		case store.EventCommit:
			f.Kind, f.Subject, f.Status = store.FactCommit, commit, "committed"
		}
		if f.Subject != "" {
			out = append(out, f)
		}
	}
	return out, covered, rows.Err()
}
