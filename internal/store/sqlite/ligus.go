package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Ligus exporter tables (migration 0501, PLAN.md WS5).

var _ store.LigusStore = (*Store)(nil)

// LigusCheckpoint implements store.LigusStore.
func (s *Store) LigusCheckpoint(ctx context.Context, source string) (int64, []byte, error) {
	var cursor int64
	var state []byte
	err := s.db.QueryRowContext(ctx, `SELECT cursor, state FROM ligus_checkpoints WHERE source = ?`, source).Scan(&cursor, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, nil
	}
	return cursor, state, err
}

// ApplyLigus implements store.LigusStore.
func (s *Store) ApplyLigus(ctx context.Context, source string, cursor int64, state []byte, u store.LigusUpdate) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	exec := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	for _, t := range u.Turns {
		if err := exec(`INSERT INTO ligus_turns (message_id, span_id, workspace_id, chat_id, agent_id, agent_name, runtime_id, role, msg_kind,
			trigger_id, host_id, run_id, retry_of, created_ns, triggered_ns, claimed_ns, first_chunk_ns, completed_ns, outcome, body_len,
			tool_calls, streaming, removed) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (message_id) DO UPDATE SET span_id=excluded.span_id, agent_id=excluded.agent_id, agent_name=excluded.agent_name,
			runtime_id=excluded.runtime_id, role=excluded.role, msg_kind=excluded.msg_kind, trigger_id=excluded.trigger_id,
			host_id=excluded.host_id, run_id=excluded.run_id, retry_of=excluded.retry_of, created_ns=excluded.created_ns,
			triggered_ns=excluded.triggered_ns, claimed_ns=excluded.claimed_ns, first_chunk_ns=excluded.first_chunk_ns,
			completed_ns=excluded.completed_ns, outcome=excluded.outcome, body_len=excluded.body_len, tool_calls=excluded.tool_calls,
			streaming=excluded.streaming, removed=excluded.removed`,
			t.MessageID, t.SpanID, t.WorkspaceID, t.ChatID, t.AgentID, t.AgentName, t.RuntimeID, t.Role, t.MsgKind, t.TriggerID, t.HostID,
			t.RunID, t.RetryOf, ns(t.CreatedAt), ns(t.TriggeredAt), ns(t.ClaimedAt), ns(t.FirstChunk), ns(t.CompletedAt),
			string(t.Outcome), t.BodyLen, t.ToolCalls, b2i(t.Streaming), b2i(t.Removed)); err != nil {
			return fmt.Errorf("ligus turn: %w", err)
		}
	}
	for _, p := range u.Proposals {
		if err := exec(`INSERT INTO ligus_proposals (id, workspace_id, chat_id, kind, status, recount_status, producing_agent_id, run_id,
			required_approvals, approvals, rejections, revises, comments, revision, parent_id, superseded_by, dismissed,
			diff_lines_added, diff_lines_removed, changed_files, created_ns, decided_ns, applied_ns)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET kind=excluded.kind, status=excluded.status, recount_status=excluded.recount_status,
			producing_agent_id=excluded.producing_agent_id, run_id=excluded.run_id, required_approvals=excluded.required_approvals,
			approvals=excluded.approvals, rejections=excluded.rejections, revises=excluded.revises, comments=excluded.comments,
			revision=excluded.revision, parent_id=excluded.parent_id, superseded_by=excluded.superseded_by, dismissed=excluded.dismissed,
			diff_lines_added=excluded.diff_lines_added, diff_lines_removed=excluded.diff_lines_removed,
			changed_files=excluded.changed_files, created_ns=excluded.created_ns, decided_ns=excluded.decided_ns,
			applied_ns=excluded.applied_ns`,
			p.ID, p.WorkspaceID, p.ChatID, p.Kind, p.Status, p.Recount, p.ProducingAgentID, p.RunID, p.Required, p.Approvals,
			p.Rejections, p.Revises, p.Comments, p.Revision, p.ParentID, p.SupersededBy, b2i(p.Dismissed), p.DiffAdded,
			p.DiffRemoved, p.ChangedFiles, ns(p.CreatedAt), ns(p.DecidedAt), ns(p.AppliedAt)); err != nil {
			return fmt.Errorf("ligus proposal: %w", err)
		}
	}
	for _, w := range u.WorkflowRuns {
		if err := exec(`INSERT INTO ligus_workflow_runs (id, workspace_id, chat_id, definition_id, name, status, run_id, started_ns,
			updated_ns, ended_ns) VALUES (?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET name=excluded.name, status=excluded.status, run_id=excluded.run_id,
			started_ns=excluded.started_ns, updated_ns=excluded.updated_ns, ended_ns=excluded.ended_ns`,
			w.ID, w.WorkspaceID, w.ChatID, w.DefinitionID, w.Name, w.Status, w.RunID, ns(w.StartedAt), ns(w.UpdatedAt),
			ns(w.EndedAt)); err != nil {
			return fmt.Errorf("ligus workflow run: %w", err)
		}
	}
	for _, sr := range u.StageRuns {
		if err := exec(`INSERT INTO ligus_stage_runs (workflow_run_id, node_id, chat_id, name, kind, agent_id, status, message_id,
			proposal_id, attempts, run_id, turn_run_id, started_ns, status_since_ns, ended_ns) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (workflow_run_id, node_id) DO UPDATE SET name=excluded.name, kind=excluded.kind, agent_id=excluded.agent_id,
			status=excluded.status, message_id=excluded.message_id, proposal_id=excluded.proposal_id, attempts=excluded.attempts,
			run_id=excluded.run_id, turn_run_id=excluded.turn_run_id, started_ns=excluded.started_ns,
			status_since_ns=excluded.status_since_ns, ended_ns=excluded.ended_ns`,
			sr.WorkflowRunID, sr.NodeID, sr.ChatID, sr.Name, sr.Kind, sr.AgentID, sr.Status, sr.MessageID, sr.ProposalID,
			sr.Attempts, sr.RunID, sr.TurnRunID, ns(sr.StartedAt), ns(sr.StatusSince), ns(sr.EndedAt)); err != nil {
			return fmt.Errorf("ligus stage run: %w", err)
		}
	}
	for _, h := range u.Hosts {
		if err := exec(`INSERT INTO ligus_hosts (id, workspace_id, kind, last_seen_ns, removed, updated_ns) VALUES (?,?,?,?,?,?)
			ON CONFLICT (workspace_id, id) DO UPDATE SET kind=excluded.kind, last_seen_ns=excluded.last_seen_ns, removed=excluded.removed,
			updated_ns=excluded.updated_ns`,
			h.ID, h.WorkspaceID, h.Kind, ns(h.LastSeen), b2i(h.Removed), now); err != nil {
			return fmt.Errorf("ligus host: %w", err)
		}
	}
	for _, a := range u.Agents {
		if err := exec(`INSERT INTO ligus_agents (id, workspace_id, name, runtime_id, host_id, removed, updated_ns) VALUES (?,?,?,?,?,?,?)
			ON CONFLICT (workspace_id, id) DO UPDATE SET name=excluded.name, runtime_id=excluded.runtime_id, host_id=excluded.host_id,
			removed=excluded.removed, updated_ns=excluded.updated_ns`,
			a.ID, a.WorkspaceID, a.Name, a.RuntimeID, a.HostID, b2i(a.Removed), now); err != nil {
			return fmt.Errorf("ligus agent: %w", err)
		}
	}
	for _, e := range u.Edges {
		if err := exec(`INSERT INTO ligus_edge_hints (from_run, to_run, kind, evidence, confidence, reason, session_id, updated_ns)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT (from_run, to_run, kind) DO UPDATE SET evidence=excluded.evidence,
			confidence=excluded.confidence, reason=excluded.reason, session_id=excluded.session_id, updated_ns=excluded.updated_ns`,
			e.From, e.To, string(e.Kind), string(e.Evidence), e.Confidence, e.Reason, e.SessionID, now); err != nil {
			return fmt.Errorf("ligus edge hint: %w", err)
		}
	}
	if state == nil {
		state = []byte{}
	}
	if err := exec(`INSERT INTO ligus_checkpoints (source, cursor, state, updated_at_ns) VALUES (?,?,?,?)
		ON CONFLICT (source) DO UPDATE SET cursor=excluded.cursor, state=excluded.state, updated_at_ns=excluded.updated_at_ns`,
		source, cursor, state, now); err != nil {
		return fmt.Errorf("ligus checkpoint: %w", err)
	}
	return tx.Commit()
}

// ligusWhere builds the WHERE clause shared by the list queries.
func ligusWhere(f store.LigusFilter, timeCol string) (string, []any) {
	q := ` WHERE 1=1`
	var args []any
	if f.WorkspaceID != "" {
		q += ` AND workspace_id = ?`
		args = append(args, f.WorkspaceID)
	}
	if f.ChatID != "" {
		q += ` AND chat_id = ?`
		args = append(args, f.ChatID)
	}
	if !f.Since.IsZero() {
		q += ` AND ` + timeCol + ` >= ?`
		args = append(args, f.Since.UnixNano())
	}
	q += ` ORDER BY ` + timeCol + `, rowid_key`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	return q, args
}

// LigusTurns implements store.LigusStore.
func (s *Store) LigusTurns(ctx context.Context, f store.LigusFilter) ([]store.LigusTurn, error) {
	where, args := ligusWhere(f, "created_ns")
	rows, err := s.db.QueryContext(ctx, `SELECT message_id, span_id, workspace_id, chat_id, agent_id, agent_name, runtime_id, role, msg_kind,
		trigger_id, host_id, run_id, retry_of, created_ns, triggered_ns, claimed_ns, first_chunk_ns, completed_ns, outcome, body_len,
		tool_calls, streaming, removed, message_id AS rowid_key FROM ligus_turns`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LigusTurn
	for rows.Next() {
		var t store.LigusTurn
		var created, trig, claimed, first, done int64
		var outcome, key string
		var streaming, removed int
		if err := rows.Scan(&t.MessageID, &t.SpanID, &t.WorkspaceID, &t.ChatID, &t.AgentID, &t.AgentName, &t.RuntimeID, &t.Role, &t.MsgKind,
			&t.TriggerID, &t.HostID, &t.RunID, &t.RetryOf, &created, &trig, &claimed, &first, &done, &outcome, &t.BodyLen,
			&t.ToolCalls, &streaming, &removed, &key); err != nil {
			return nil, err
		}
		t.CreatedAt, t.TriggeredAt, t.ClaimedAt, t.FirstChunk, t.CompletedAt = fromNS(created), fromNS(trig), fromNS(claimed), fromNS(first), fromNS(done)
		t.Outcome, t.Streaming, t.Removed = model.Outcome(outcome), streaming == 1, removed == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// LigusProposals implements store.LigusStore.
func (s *Store) LigusProposals(ctx context.Context, f store.LigusFilter) ([]store.LigusProposal, error) {
	where, args := ligusWhere(f, "created_ns")
	rows, err := s.db.QueryContext(ctx, `SELECT id, workspace_id, chat_id, kind, status, recount_status, producing_agent_id, run_id,
		required_approvals, approvals, rejections, revises, comments, revision, parent_id, superseded_by, dismissed,
		diff_lines_added, diff_lines_removed, changed_files, created_ns, decided_ns, applied_ns, id AS rowid_key FROM ligus_proposals`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LigusProposal
	for rows.Next() {
		var p store.LigusProposal
		var dismissed int
		var created, decided, applied int64
		var key string
		if err := rows.Scan(&p.ID, &p.WorkspaceID, &p.ChatID, &p.Kind, &p.Status, &p.Recount, &p.ProducingAgentID, &p.RunID,
			&p.Required, &p.Approvals, &p.Rejections, &p.Revises, &p.Comments, &p.Revision, &p.ParentID, &p.SupersededBy,
			&dismissed, &p.DiffAdded, &p.DiffRemoved, &p.ChangedFiles, &created, &decided, &applied, &key); err != nil {
			return nil, err
		}
		p.Dismissed = dismissed == 1
		p.CreatedAt, p.DecidedAt, p.AppliedAt = fromNS(created), fromNS(decided), fromNS(applied)
		out = append(out, p)
	}
	return out, rows.Err()
}

// LigusWorkflowRuns implements store.LigusStore.
func (s *Store) LigusWorkflowRuns(ctx context.Context, f store.LigusFilter) ([]store.LigusWorkflowRun, error) {
	where, args := ligusWhere(f, "started_ns")
	rows, err := s.db.QueryContext(ctx, `SELECT id, workspace_id, chat_id, definition_id, name, status, run_id, started_ns, updated_ns,
		ended_ns, id AS rowid_key FROM ligus_workflow_runs`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LigusWorkflowRun
	for rows.Next() {
		var w store.LigusWorkflowRun
		var started, updated, ended int64
		var key string
		if err := rows.Scan(&w.ID, &w.WorkspaceID, &w.ChatID, &w.DefinitionID, &w.Name, &w.Status, &w.RunID, &started, &updated,
			&ended, &key); err != nil {
			return nil, err
		}
		w.StartedAt, w.UpdatedAt, w.EndedAt = fromNS(started), fromNS(updated), fromNS(ended)
		out = append(out, w)
	}
	return out, rows.Err()
}

// LigusStageRuns implements store.LigusStore. An empty id lists every stage.
func (s *Store) LigusStageRuns(ctx context.Context, workflowRunID string) ([]store.LigusStageRun, error) {
	q := `SELECT workflow_run_id, node_id, chat_id, name, kind, agent_id, status, message_id, proposal_id, attempts, run_id,
		turn_run_id, started_ns, status_since_ns, ended_ns FROM ligus_stage_runs`
	var args []any
	if workflowRunID != "" {
		q += ` WHERE workflow_run_id = ?`
		args = append(args, workflowRunID)
	}
	q += ` ORDER BY workflow_run_id, started_ns, node_id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LigusStageRun
	for rows.Next() {
		var sr store.LigusStageRun
		var started, since, ended int64
		if err := rows.Scan(&sr.WorkflowRunID, &sr.NodeID, &sr.ChatID, &sr.Name, &sr.Kind, &sr.AgentID, &sr.Status, &sr.MessageID,
			&sr.ProposalID, &sr.Attempts, &sr.RunID, &sr.TurnRunID, &started, &since, &ended); err != nil {
			return nil, err
		}
		sr.StartedAt, sr.StatusSince, sr.EndedAt = fromNS(started), fromNS(since), fromNS(ended)
		out = append(out, sr)
	}
	return out, rows.Err()
}

// LigusHosts implements store.LigusStore. An empty workspace lists all.
func (s *Store) LigusHosts(ctx context.Context, workspaceID string) ([]store.LigusHost, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, workspace_id, kind, last_seen_ns, removed FROM ligus_hosts
		WHERE ? = '' OR workspace_id = ? ORDER BY workspace_id, id`, workspaceID, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LigusHost
	for rows.Next() {
		var h store.LigusHost
		var seen int64
		var removed int
		if err := rows.Scan(&h.ID, &h.WorkspaceID, &h.Kind, &seen, &removed); err != nil {
			return nil, err
		}
		h.LastSeen, h.Removed = fromNS(seen), removed == 1
		out = append(out, h)
	}
	return out, rows.Err()
}

// LigusAgents implements store.LigusStore. An empty workspace lists all.
func (s *Store) LigusAgents(ctx context.Context, workspaceID string) ([]store.LigusAgent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, workspace_id, name, runtime_id, host_id, removed FROM ligus_agents
		WHERE ? = '' OR workspace_id = ? ORDER BY workspace_id, name, id`, workspaceID, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LigusAgent
	for rows.Next() {
		var a store.LigusAgent
		var removed int
		if err := rows.Scan(&a.ID, &a.WorkspaceID, &a.Name, &a.RuntimeID, &a.HostID, &removed); err != nil {
			return nil, err
		}
		a.Removed = removed == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

// LigusEdgeHints implements store.LigusStore.
func (s *Store) LigusEdgeHints(ctx context.Context) ([]store.LigusEdgeHint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT from_run, to_run, kind, evidence, confidence, reason, session_id
		FROM ligus_edge_hints ORDER BY from_run, to_run, kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LigusEdgeHint
	for rows.Next() {
		var e store.LigusEdgeHint
		var kind, ev string
		if err := rows.Scan(&e.From, &e.To, &kind, &ev, &e.Confidence, &e.Reason, &e.SessionID); err != nil {
			return nil, err
		}
		e.Kind, e.Evidence = model.EdgeKind(kind), model.Evidence(ev)
		out = append(out, e)
	}
	return out, rows.Err()
}
