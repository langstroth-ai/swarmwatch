package sqlite

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var _ store.ColonyStore = (*Store)(nil)

// ColonyEdges implements store.ColonyStore.
func (s *Store) ColonyEdges(ctx context.Context, kinds []model.EdgeKind, since time.Time) ([]model.Edge, error) {
	q := `SELECT from_run, to_run, kind, evidence, confidence, reason, ready_ns, claimed_ns FROM edges
		WHERE (ready_ns >= ? OR claimed_ns >= ? OR (ready_ns > 0 AND claimed_ns = 0))`
	args := []any{ns(since), ns(since)}
	if len(kinds) > 0 {
		q += ` AND kind IN (` + placeholders(len(kinds)) + `)`
		for _, k := range kinds {
			args = append(args, string(k))
		}
	}
	q += ` ORDER BY ready_ns, from_run, to_run, kind`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Edge
	for rows.Next() {
		var e model.Edge
		var kind, ev string
		var ready, claimed int64
		if err := rows.Scan(&e.From, &e.To, &kind, &ev, &e.Confidence, &e.Reason, &ready, &claimed); err != nil {
			return nil, err
		}
		e.Kind, e.Evidence = model.EdgeKind(kind), model.Evidence(ev)
		e.ReadyAt, e.ClaimedAt = fromNS(ready), fromNS(claimed)
		if ready != 0 && claimed != 0 {
			e.WaitMS = max(claimed-ready, 0) / int64(time.Millisecond)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RunStations implements store.ColonyStore.
func (s *Store) RunStations(ctx context.Context, ids []string) (map[string]store.RunStation, error) {
	out := map[string]store.RunStation{}
	err := inChunks(ids, func(chunk []any, ph string) error {
		rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.runtime, r.agent_name,
			COALESCE(st.workflow_run_id, ''), COALESCE(st.stage_id, ''), COALESCE(st.stage_kind, ''), COALESCE(st.stage_status, ''),
			COALESCE((SELECT l.name FROM ligus_stage_runs l WHERE l.run_id = r.id LIMIT 1), '')
			FROM runs r LEFT JOIN run_state st ON st.run_id = r.id WHERE r.id IN (`+ph+`)`, chunk...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rs store.RunStation
			if err := rows.Scan(&rs.RunID, &rs.Runtime, &rs.AgentName, &rs.WorkflowRunID, &rs.StageID, &rs.StageKind,
				&rs.StageStatus, &rs.StageName); err != nil {
				return err
			}
			out[rs.RunID] = rs
		}
		return rows.Err()
	})
	return out, err
}

// EventsByName implements store.ColonyStore.
func (s *Store) EventsByName(ctx context.Context, names []string, from, to time.Time, limit int) ([]store.ColonyEvent, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10000
	}
	args := make([]any, 0, len(names)+3)
	for _, n := range names {
		args = append(args, n)
	}
	args = append(args, ns(from), ns(to), limit)
	rows, err := s.db.QueryContext(ctx, `SELECT name, runtime, time_ns, trace_id, span_id, session_id, agent_id, parent_agent_id,
		model, run_id, attrs FROM events WHERE name IN (`+placeholders(len(names))+`) AND time_ns >= ? AND time_ns < ?
		ORDER BY time_ns, id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ColonyEvent
	for rows.Next() {
		var e store.ColonyEvent
		var t int64
		var attrs string
		if err := rows.Scan(&e.Name, &e.Runtime, &t, &e.TraceID, &e.SpanID, &e.SessionID, &e.AgentID, &e.ParentAgent,
			&e.Model, &e.RunID, &attrs); err != nil {
			return nil, err
		}
		e.Time = fromNS(t)
		_ = json.Unmarshal([]byte(attrs), &e.Attributes)
		out = append(out, e)
	}
	return out, rows.Err()
}

// RunAttrValues implements store.ColonyStore.
func (s *Store) RunAttrValues(ctx context.Context, key string, since time.Time) (map[string]string, error) {
	path := `$."` + strings.ReplaceAll(key, `"`, ``) + `"`
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, v FROM (
			SELECT run_id, json_extract(attrs, ?) AS v, start_ns AS t FROM spans WHERE start_ns >= ? AND run_id != ''
			UNION ALL
			SELECT run_id, json_extract(attrs, ?) AS v, time_ns AS t FROM events WHERE time_ns >= ? AND run_id != ''
		) WHERE v IS NOT NULL AND v != '' ORDER BY t`, path, ns(since), path, ns(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var run, v string
		if err := rows.Scan(&run, &v); err != nil {
			return nil, err
		}
		out[run] = v
	}
	return out, rows.Err()
}

// LiveOutcomes implements store.OutcomeReader.
func (s *Store) LiveOutcomes(ctx context.Context, since time.Time) ([]store.Outcome, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, subject_kind, subject_id, kind, success, value, actual_s, source, time_ns, linked,
		judge_model, judge_prompt_version, human_graded FROM outcomes WHERE source != 'offline' AND time_ns >= ? ORDER BY time_ns, id`,
		ns(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Outcome
	for rows.Next() {
		var o store.Outcome
		var succ, human, t int64
		var linked string
		if err := rows.Scan(&o.ID, &o.SubjectKind, &o.SubjectID, &o.Kind, &succ, &o.Value, &o.ActualS, &o.Source, &t, &linked,
			&o.JudgeModel, &o.JudgePromptVersion, &human); err != nil {
			return nil, err
		}
		o.Success, o.HumanGraded, o.Time = succ == 1, human == 1, fromNS(t)
		_ = json.Unmarshal([]byte(linked), &o.Linked)
		out = append(out, o)
	}
	return out, rows.Err()
}

// EdgesTouching implements store.ColonyStore.
func (s *Store) EdgesTouching(ctx context.Context, runIDs []string) ([]model.Edge, error) {
	seen := map[[3]string]bool{}
	var out []model.Edge
	err := inChunks(runIDs, func(chunk []any, ph string) error {
		rows, err := s.db.QueryContext(ctx, `SELECT from_run, to_run, kind, evidence, confidence, reason, ready_ns, claimed_ns FROM edges
			WHERE from_run IN (`+ph+`) OR to_run IN (`+ph+`)`, append(chunk, chunk...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e model.Edge
			var kind, ev string
			var ready, claimed int64
			if err := rows.Scan(&e.From, &e.To, &kind, &ev, &e.Confidence, &e.Reason, &ready, &claimed); err != nil {
				return err
			}
			k := [3]string{e.From, e.To, kind}
			if seen[k] {
				continue
			}
			seen[k] = true
			e.Kind, e.Evidence = model.EdgeKind(kind), model.Evidence(ev)
			e.ReadyAt, e.ClaimedAt = fromNS(ready), fromNS(claimed)
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}
