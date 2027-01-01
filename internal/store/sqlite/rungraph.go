package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Run-graph tables of PLAN.md WS2 (migration 0201): turns, run_links,
// run_state, stalls, host_liveness.

// replaceGraphExtras replaces a session's turns, link keys and run state in
// ReplaceGraph's transaction, then re-applies current stall verdicts to the
// fresh rows so a reassembly does not clear them until the next tick.
func replaceGraphExtras(ctx context.Context, tx *sql.Tx, ref store.SessionRef, g store.Graph) error {
	for _, tbl := range []string{"turns", "run_links", "run_state"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl+` WHERE runtime = ? AND session_id = ?`, ref.Runtime, ref.SessionID); err != nil {
			return err
		}
	}
	if len(g.Turns) > 0 {
		st, err := tx.PrepareContext(ctx, `INSERT INTO turns (`+turnCols+`) VALUES (`+placeholders(35)+`)
			ON CONFLICT (id) DO NOTHING`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, t := range g.Turns {
			if t.Runtime == "" {
				t.Runtime, t.SessionID = ref.Runtime, ref.SessionID
			}
			if _, err := st.ExecContext(ctx, turnArgs(t)...); err != nil {
				return fmt.Errorf("insert turn: %w", err)
			}
		}
	}
	if len(g.Links) > 0 {
		st, err := tx.PrepareContext(ctx, `INSERT INTO run_links (run_id, turn_id, role, key, time_ns, meta, runtime, session_id)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, l := range g.Links {
			if _, err := st.ExecContext(ctx, l.RunID, l.TurnID, l.Role, l.Key, ns(l.Time), l.Meta, ref.Runtime, ref.SessionID); err != nil {
				return fmt.Errorf("insert link: %w", err)
			}
		}
	}
	if len(g.States) > 0 {
		st, err := tx.PrepareContext(ctx, `INSERT INTO run_state (run_id, runtime, session_id, last_progress_ns, open_turns, host_id,
			endpoint, workflow_run_id, stage_id, stage_kind, stage_status, gate_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (run_id) DO UPDATE SET runtime=excluded.runtime, session_id=excluded.session_id,
			last_progress_ns=excluded.last_progress_ns, open_turns=excluded.open_turns, host_id=excluded.host_id,
			endpoint=excluded.endpoint, workflow_run_id=excluded.workflow_run_id, stage_id=excluded.stage_id,
			stage_kind=excluded.stage_kind, stage_status=excluded.stage_status, gate_id=excluded.gate_id`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, s := range g.States {
			if _, err := st.ExecContext(ctx, s.RunID, ref.Runtime, ref.SessionID, ns(s.LastProgress), s.OpenTurns, s.HostID,
				s.Endpoint, s.WorkflowRunID, s.StageID, s.StageKind, s.StageStatus, s.GateID); err != nil {
				return fmt.Errorf("insert run state: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status = (SELECT state FROM stalls s WHERE s.subject_kind = 'run' AND s.subject_id = runs.id)
		WHERE runtime = ? AND session_id = ? AND status = 'open'
		AND id IN (SELECT subject_id FROM stalls WHERE subject_kind = 'run')`, ref.Runtime, ref.SessionID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE turns SET outcome = (SELECT state FROM stalls s WHERE s.subject_kind = 'turn' AND s.subject_id = turns.id)
		WHERE runtime = ? AND session_id = ? AND open = 1
		AND id IN (SELECT subject_id FROM stalls WHERE subject_kind = 'turn')`, ref.Runtime, ref.SessionID)
	return err
}

const turnCols = `id, run_id, runtime, session_id, agent_name, seq, trigger_id, trigger_kind, output_id, open, outcome, error_type,
	retry_of, host_id, endpoint, triggered_ns, start_ns, end_ns, last_progress_ns, queue_ms, start_ms, ttft_ms,
	blocked_on_user_ms, duration_ms, queue_evidence, tool_calls, model_calls, input_tokens, output_tokens,
	cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, host, host_source`

func nullInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func turnArgs(t model.Turn) []any {
	u := t.Usage
	return []any{t.ID, t.RunID, t.Runtime, t.SessionID, t.AgentName, t.Seq, t.TriggerID, string(t.TriggerKind), t.OutputID,
		b2i(t.Open), string(t.Outcome), t.ErrorType, t.RetryOf, t.HostID, t.Endpoint, ns(t.TriggeredAt), ns(t.Start), ns(t.End),
		ns(t.LastProgress), nullInt(t.QueueMS), nullInt(t.StartMS), nullInt(t.TTFTMS), nullInt(t.BlockedOnUserMS),
		nullInt(t.DurationMS), string(t.QueueEvidence), t.ToolCalls, t.ModelCalls, u.InputTokens, u.OutputTokens,
		u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens, u.CostUSD, t.Host, t.HostSource}
}

func scanTurn(sc scanner) (model.Turn, error) {
	var t model.Turn
	var trig, outcome, qev string
	var open int
	var trigNS, start, end, last int64
	var q, sm, tt, bl, du sql.NullInt64
	u := &t.Usage
	if err := sc.Scan(&t.ID, &t.RunID, &t.Runtime, &t.SessionID, &t.AgentName, &t.Seq, &t.TriggerID, &trig, &t.OutputID,
		&open, &outcome, &t.ErrorType, &t.RetryOf, &t.HostID, &t.Endpoint, &trigNS, &start, &end, &last, &q, &sm, &tt, &bl,
		&du, &qev, &t.ToolCalls, &t.ModelCalls, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens,
		&u.ReasoningTokens, &u.CostUSD, &t.Host, &t.HostSource); err != nil {
		return t, err
	}
	t.TriggerKind, t.Outcome, t.QueueEvidence = model.TriggerKind(trig), model.Outcome(outcome), model.Evidence(qev)
	t.Open = open == 1
	t.TriggeredAt, t.Start, t.End, t.LastProgress = fromNS(trigNS), fromNS(start), fromNS(end), fromNS(last)
	ptr := func(n sql.NullInt64) *int64 {
		if !n.Valid {
			return nil
		}
		v := n.Int64
		return &v
	}
	t.QueueMS, t.StartMS, t.TTFTMS, t.BlockedOnUserMS, t.DurationMS = ptr(q), ptr(sm), ptr(tt), ptr(bl), ptr(du)
	u.Reported = u.Total() > 0
	return t, nil
}

// Turns implements store.Store.
func (s *Store) Turns(ctx context.Context, f store.TurnFilter) ([]model.Turn, error) {
	q := `SELECT ` + prefixed("t", turnCols) + ` FROM turns t`
	var where []string
	var args []any
	if f.RootID != "" {
		q += ` JOIN runs r ON r.id = t.run_id`
		where = append(where, `r.root_id = ?`)
		args = append(args, f.RootID)
	}
	add := func(cond string, v any) {
		where = append(where, cond)
		args = append(args, v)
	}
	if f.RunID != "" {
		add(`t.run_id = ?`, f.RunID)
	}
	if f.AgentName != "" {
		add(`t.agent_name = ?`, f.AgentName)
	}
	if f.Runtime != "" {
		add(`t.runtime = ?`, f.Runtime)
	}
	if f.Outcome != "" {
		add(`t.outcome = ?`, string(f.Outcome))
	}
	if f.Open != nil {
		add(`t.open = ?`, b2i(*f.Open))
	}
	if !f.Since.IsZero() {
		add(`t.start_ns >= ?`, f.Since.UnixNano())
	}
	if !f.Until.IsZero() {
		add(`t.start_ns < ?`, f.Until.UnixNano())
	}
	if f.Host != "" {
		names := hostNames(f.Host, f.HostNames)
		where = append(where, `t.host IN (`+placeholders(len(names))+`)`)
		for _, n := range names {
			args = append(args, n)
		}
	}
	switch f.Endpoint {
	case "":
	case "*":
		where = append(where, `t.endpoint != ''`)
	default:
		add(`t.endpoint = ?`, f.Endpoint)
	}
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 500
	}
	limit = min(limit, 10000)
	if f.RunID != "" || f.RootID != "" {
		q += ` ORDER BY t.start_ns, t.run_id, t.seq LIMIT ?`
	} else {
		q += ` ORDER BY t.start_ns DESC, t.id LIMIT ?`
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Turn{}
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateTurnQueues implements store.Store.
func (s *Store) UpdateTurnQueues(ctx context.Context, turns []model.Turn) error {
	if len(turns) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.PrepareContext(ctx, `UPDATE turns SET queue_ms = ?, queue_evidence = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, t := range turns {
		if _, err := st.ExecContext(ctx, nullInt(t.QueueMS), string(t.QueueEvidence), t.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const stallCols = `subject_kind, subject_id, run_id, root_id, state, reason, since_ns, detail, host_id, endpoint, gate_id, evaluated_ns`

// Stalls implements store.Store.
func (s *Store) Stalls(ctx context.Context, f store.StallFilter) ([]model.Stall, error) {
	q := `SELECT ` + stallCols + ` FROM stalls WHERE 1=1`
	var args []any
	if f.SubjectKind != "" {
		q += ` AND subject_kind = ?`
		args = append(args, f.SubjectKind)
	}
	if f.RootID != "" {
		q += ` AND root_id = ?`
		args = append(args, f.RootID)
	}
	if f.Reason != "" {
		q += ` AND reason = ?`
		args = append(args, string(f.Reason))
	}
	q += ` ORDER BY since_ns, subject_kind, subject_id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Stall{}
	for rows.Next() {
		var v model.Stall
		var reason string
		var since, eval int64
		if err := rows.Scan(&v.SubjectKind, &v.SubjectID, &v.RunID, &v.RootID, &v.State, &reason, &since, &v.Detail,
			&v.HostID, &v.Endpoint, &v.GateID, &eval); err != nil {
			return nil, err
		}
		v.Reason, v.Since, v.EvaluatedAt = model.StallReason(reason), fromNS(since), fromNS(eval)
		out = append(out, v)
	}
	return out, rows.Err()
}

// ReplaceStalls implements store.Store.
func (s *Store) ReplaceStalls(ctx context.Context, verdicts []model.Stall) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM stalls`); err != nil {
		return err
	}
	if len(verdicts) > 0 {
		st, err := tx.PrepareContext(ctx, `INSERT INTO stalls (`+stallCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT DO NOTHING`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, v := range verdicts {
			if _, err := st.ExecContext(ctx, v.SubjectKind, v.SubjectID, v.RunID, v.RootID, v.State, string(v.Reason),
				ns(v.Since), v.Detail, v.HostID, v.Endpoint, v.GateID, ns(v.EvaluatedAt)); err != nil {
				return fmt.Errorf("insert stall: %w", err)
			}
		}
	}
	for _, q := range []string{
		// Runs and turns whose verdict went away are open again.
		`UPDATE runs SET status = 'open' WHERE status IN ('stalled', 'abandoned')
			AND id NOT IN (SELECT subject_id FROM stalls WHERE subject_kind = 'run')`,
		`UPDATE runs SET status = (SELECT state FROM stalls s WHERE s.subject_kind = 'run' AND s.subject_id = runs.id)
			WHERE status IN ('open', 'stalled', 'abandoned') AND id IN (SELECT subject_id FROM stalls WHERE subject_kind = 'run')`,
		`UPDATE turns SET outcome = '' WHERE open = 1 AND outcome != ''
			AND id NOT IN (SELECT subject_id FROM stalls WHERE subject_kind = 'turn')`,
		`UPDATE turns SET outcome = (SELECT state FROM stalls s WHERE s.subject_kind = 'turn' AND s.subject_id = turns.id)
			WHERE open = 1 AND id IN (SELECT subject_id FROM stalls WHERE subject_kind = 'turn')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// OpenWork implements store.Store.
func (s *Store) OpenWork(ctx context.Context) (store.OpenWork, error) {
	var w store.OpenWork
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.root_id, r.parent_id, r.status, r.end_ns,
		COALESCE(st.last_progress_ns, 0), COALESCE(st.open_turns, 0), COALESCE(st.host_id, ''), COALESCE(st.endpoint, ''),
		COALESCE(st.workflow_run_id, ''), COALESCE(st.stage_id, ''), COALESCE(st.stage_kind, ''),
		COALESCE(st.stage_status, ''), COALESCE(st.gate_id, '')
		FROM runs r LEFT JOIN run_state st ON st.run_id = r.id
		WHERE r.status IN ('open', 'stalled', 'abandoned') ORDER BY r.id`)
	if err != nil {
		return w, err
	}
	defer rows.Close()
	for rows.Next() {
		var rs model.RunState
		var status string
		var end, last int64
		if err := rows.Scan(&rs.RunID, &rs.RootID, &rs.ParentID, &status, &end, &last, &rs.OpenTurns, &rs.HostID, &rs.Endpoint,
			&rs.WorkflowRunID, &rs.StageID, &rs.StageKind, &rs.StageStatus, &rs.GateID); err != nil {
			return w, err
		}
		rs.Status = model.RunStatus(status)
		rs.LastProgress = fromNS(last)
		if rs.LastProgress.IsZero() {
			rs.LastProgress = fromNS(end)
		}
		w.Runs = append(w.Runs, rs)
	}
	if err := rows.Err(); err != nil {
		return w, err
	}
	open := true
	if w.Turns, err = s.Turns(ctx, store.TurnFilter{Open: &open, Limit: 10000}); err != nil {
		return w, err
	}
	hrows, err := s.db.QueryContext(ctx, `SELECT host_id, last_seen_ns, offline_ns FROM host_liveness ORDER BY host_id`)
	if err != nil {
		return w, err
	}
	defer hrows.Close()
	for hrows.Next() {
		var h model.HostLiveness
		var seen, off int64
		if err := hrows.Scan(&h.HostID, &seen, &off); err != nil {
			return w, err
		}
		h.LastSeen, h.OfflineAt = fromNS(seen), fromNS(off)
		w.Hosts = append(w.Hosts, h)
	}
	return w, hrows.Err()
}

// RecordHostLiveness implements store.Store.
func (s *Store) RecordHostLiveness(ctx context.Context, hs []model.HostLiveness) error {
	if len(hs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, h := range hs {
		if h.HostID == "" {
			continue
		}
		// A host bound to a per-source token (source != '') is updated only
		// by that source; an unbound host is bound by the first source
		// that reports it.
		if _, err := tx.ExecContext(ctx, `INSERT INTO host_liveness (host_id, last_seen_ns, offline_ns, source) VALUES (?,?,?,?)
			ON CONFLICT (host_id) DO UPDATE SET last_seen_ns = MAX(last_seen_ns, excluded.last_seen_ns),
			offline_ns = MAX(offline_ns, excluded.offline_ns),
			source = CASE WHEN host_liveness.source = '' THEN excluded.source ELSE host_liveness.source END
			WHERE host_liveness.source = '' OR host_liveness.source = excluded.source`, h.HostID, ns(h.LastSeen), ns(h.OfflineAt), h.Source); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MetricPointsBetween implements store.Store.
func (s *Store) MetricPointsBetween(ctx context.Context, names []string, from, to time.Time) ([]model.MetricPoint, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := []any{}
	for _, n := range names {
		args = append(args, n)
	}
	args = append(args, from.UnixNano(), to.UnixNano())
	rows, err := s.db.QueryContext(ctx, `SELECT name, runtime, time_ns, value, temporality, labels FROM metric_points
		WHERE name IN (`+placeholders(len(names))+`) AND time_ns BETWEEN ? AND ? ORDER BY time_ns`, args...)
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

const linkCols = `run_id, turn_id, role, key, time_ns, meta, runtime, session_id`

type linkRow struct {
	model.RunLink
	runtime, session string
}

func scanLinks(rows *sql.Rows) ([]linkRow, error) {
	defer rows.Close()
	var out []linkRow
	for rows.Next() {
		var l linkRow
		var t int64
		if err := rows.Scan(&l.RunID, &l.TurnID, &l.Role, &l.Key, &t, &l.Meta, &l.runtime, &l.session); err != nil {
			return nil, err
		}
		l.Time = fromNS(t)
		out = append(out, l)
	}
	return out, rows.Err()
}

// inChunks runs fn over vals in chunks small enough for SQLite's variable
// limit.
func inChunks(vals []string, fn func(chunk []any, ph string) error) error {
	const size = 500
	for i := 0; i < len(vals); i += size {
		end := min(i+size, len(vals))
		chunk := make([]any, 0, end-i)
		for _, v := range vals[i:end] {
			chunk = append(chunk, v)
		}
		if err := fn(chunk, placeholders(len(chunk))); err != nil {
			return err
		}
	}
	return nil
}

// SessionsProviding implements store.Store.
func (s *Store) SessionsProviding(ctx context.Context, key string) ([]store.SessionRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT runtime, session_id FROM run_links
		WHERE key = ? AND role = 'provides' ORDER BY runtime, session_id`, key)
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

// LinkNeighbourhood implements store.Store.
func (s *Store) LinkNeighbourhood(ctx context.Context, refs []store.SessionRef) (store.LinkSet, error) {
	var set store.LinkSet
	type lk struct{ run, turn, role, key string }
	seen := map[lk]bool{}
	var all []linkRow
	addRows := func(rs []linkRow) {
		for _, r := range rs {
			k := lk{r.RunID, r.TurnID, r.Role, r.Key}
			if !seen[k] {
				seen[k] = true
				all = append(all, r)
			}
		}
	}
	scope := map[string]bool{}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM run_links WHERE key >= 'span:' AND key < 'span;' AND role = 'needs' LIMIT 1`).Scan(&one)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return set, err
	}
	spanNeeds := err == nil
	for _, ref := range refs {
		rows, err := s.db.QueryContext(ctx, `SELECT `+linkCols+` FROM run_links WHERE runtime = ? AND session_id = ?`, ref.Runtime, ref.SessionID)
		if err != nil {
			return set, err
		}
		own, err := scanLinks(rows)
		if err != nil {
			return set, err
		}
		addRows(own)
		for _, l := range own {
			scope[l.RunID] = true
		}
		// Children in other sessions whose TRACEPARENT points into this one
		// (skipped while no run anywhere needs a span).
		if !spanNeeds {
			continue
		}
		crows, err := s.db.QueryContext(ctx, `SELECT `+prefixed("l", linkCols)+` FROM spans sp
			JOIN run_links l ON l.key = 'span:' || sp.trace_id || '/' || sp.span_id AND l.role = 'needs'
			WHERE sp.runtime = ? AND sp.session_id = ?`, ref.Runtime, ref.SessionID)
		if err != nil {
			return set, err
		}
		kids, err := scanLinks(crows)
		if err != nil {
			return set, err
		}
		addRows(kids)
	}
	// Two hops: everything sharing a key, then every link of the needers
	// found, then the providers of their keys.
	byKeys := func(keys []string, role string) error {
		return inChunks(keys, func(chunk []any, ph string) error {
			q := `SELECT ` + linkCols + ` FROM run_links WHERE key IN (` + ph + `)`
			if role != "" {
				q += ` AND role = '` + role + `'`
			}
			rows, err := s.db.QueryContext(ctx, q, chunk...)
			if err != nil {
				return err
			}
			rs, err := scanLinks(rows)
			if err != nil {
				return err
			}
			addRows(rs)
			return nil
		})
	}
	keysOf := func(rs []linkRow) []string {
		m := map[string]bool{}
		for _, r := range rs {
			m[r.Key] = true
		}
		return sortedKeys(m)
	}
	if err := byKeys(keysOf(all), ""); err != nil {
		return set, err
	}
	needers := map[string]bool{}
	for _, r := range all {
		if r.Role == model.LinkNeeds {
			needers[r.RunID] = true
		}
	}
	if err := inChunks(sortedKeys(needers), func(chunk []any, ph string) error {
		rows, err := s.db.QueryContext(ctx, `SELECT `+linkCols+` FROM run_links WHERE run_id IN (`+ph+`) AND role = 'needs'`, chunk...)
		if err != nil {
			return err
		}
		rs, err := scanLinks(rows)
		if err != nil {
			return err
		}
		addRows(rs)
		return nil
	}); err != nil {
		return set, err
	}
	var needKeys []string
	for _, r := range all {
		if r.Role == model.LinkNeeds {
			needKeys = append(needKeys, r.Key)
		}
	}
	if err := byKeys(needKeys, model.LinkProvides); err != nil {
		return set, err
	}
	// Span keys are provided by whichever run owns the span, in another
	// session (same-session parents are the in-session assembler's job).
	for _, r := range append([]linkRow(nil), all...) {
		if r.Role != model.LinkNeeds || !strings.HasPrefix(r.Key, "span:") {
			continue
		}
		tid, sid, _ := strings.Cut(strings.TrimPrefix(r.Key, "span:"), "/")
		var run, rt, sess string
		err := s.db.QueryRowContext(ctx, `SELECT run_id, runtime, session_id FROM spans WHERE trace_id = ? AND span_id = ?`, tid, sid).Scan(&run, &rt, &sess)
		if errors.Is(err, sql.ErrNoRows) || run == "" || (rt == r.runtime && sess == r.session) {
			continue
		}
		if err != nil {
			return set, err
		}
		addRows([]linkRow{{RunLink: model.RunLink{RunID: run, Role: model.LinkProvides, Key: r.Key}, runtime: rt, session: sess}})
	}
	for _, r := range all {
		set.Links = append(set.Links, r.RunLink)
		if r.Role == model.LinkNeeds {
			scope[r.RunID] = true
		}
	}
	set.Runs = sortedKeys(scope)
	return set, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ApplyCrossLinks implements store.Store.
func (s *Store) ApplyCrossLinks(ctx context.Context, runs []string, edges []model.Edge, parents map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := inChunks(runs, func(chunk []any, ph string) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM edges WHERE session_id = '' AND (from_run IN (`+ph+`) OR to_run IN (`+ph+`))`,
			append(chunk, chunk...)...)
		return err
	}); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM edges WHERE session_id = ''
		AND (from_run NOT IN (SELECT id FROM runs) OR to_run NOT IN (SELECT id FROM runs))`); err != nil {
		return err
	}
	for _, e := range edges {
		if _, err := tx.ExecContext(ctx, `INSERT INTO edges (from_run, to_run, kind, evidence, confidence, reason, runtime, session_id,
			ready_ns, claimed_ns) VALUES (?,?,?,?,?,?,'','',?,?) ON CONFLICT (from_run, to_run, kind) DO NOTHING`,
			e.From, e.To, string(e.Kind), string(e.Evidence), e.Confidence, e.Reason, ns(e.ReadyAt), ns(e.ClaimedAt)); err != nil {
			return fmt.Errorf("insert cross edge: %w", err)
		}
	}
	// Tree parents, for runs without an in-session parent.
	touched := map[string]bool{}
	for _, id := range runs {
		var inSession int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM edges WHERE to_run = ? AND kind = 'spawn' AND session_id != ''`, id).Scan(&inSession); err != nil {
			return err
		}
		if inSession > 0 {
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE runs SET parent_id = ? WHERE id = ?`, parents[id], id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			touched[id] = true
		}
	}
	for _, p := range parents {
		touched[p] = true
	}
	// Roots: walk up from every touched run to its top, then stamp the top
	// on its whole subtree.
	tops := map[string]bool{}
	for id := range touched {
		top, err := topOf(ctx, tx, id)
		if err != nil {
			return err
		}
		if top != "" {
			tops[top] = true
		}
	}
	for _, top := range sortedKeys(tops) {
		frontier := []string{top}
		seen := map[string]bool{top: true}
		for len(frontier) > 0 {
			if err := inChunks(frontier, func(chunk []any, ph string) error {
				_, err := tx.ExecContext(ctx, `UPDATE runs SET root_id = ? WHERE id IN (`+ph+`) AND root_id != ?`,
					append(append([]any{top}, chunk...), top)...)
				return err
			}); err != nil {
				return err
			}
			var next []string
			if err := inChunks(frontier, func(chunk []any, ph string) error {
				rows, err := tx.QueryContext(ctx, `SELECT id FROM runs WHERE parent_id IN (`+ph+`)`, chunk...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						return err
					}
					if !seen[id] {
						seen[id] = true
						next = append(next, id)
					}
				}
				return rows.Err()
			}); err != nil {
				return err
			}
			frontier = next
		}
	}
	return tx.Commit()
}

// topOf follows parent_id up to the tree's top ("" if id is unknown).
func topOf(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	seen := map[string]bool{}
	prev, cur := "", id
	for !seen[cur] {
		seen[cur] = true
		var parent string
		err := tx.QueryRowContext(ctx, `SELECT parent_id FROM runs WHERE id = ?`, cur).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) {
			return prev, nil // unknown run, or a dangling parent: the last known run is the top
		}
		if err != nil {
			return "", err
		}
		if parent == "" {
			return cur, nil
		}
		prev, cur = cur, parent
	}
	return cur, nil // a cycle: any member will do
}
