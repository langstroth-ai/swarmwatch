package sqlite

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var _ store.PendingStore = (*Store)(nil)

const markPendingSQL = `INSERT INTO assembly_pending (runtime, session_id, seq, marked_ns) VALUES (?, ?, 1, ?)
	ON CONFLICT (runtime, session_id) DO UPDATE SET seq = seq + 1`

// MarkPending marks sessions as awaiting assembly (WriteBatch does this in
// its own transaction).
func (s *Store) MarkPending(ctx context.Context, refs []store.SessionRef) error {
	now := time.Now().UnixNano()
	for _, r := range refs {
		if r.SessionID == "" {
			continue
		}
		if _, err := s.db.ExecContext(ctx, markPendingSQL, r.Runtime, r.SessionID, now); err != nil {
			return err
		}
	}
	return nil
}

// PendingSessions implements store.PendingStore.
func (s *Store) PendingSessions(ctx context.Context) ([]store.PendingSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT runtime, session_id, seq, marked_ns FROM assembly_pending ORDER BY marked_ns, runtime, session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.PendingSession
	for rows.Next() {
		var p store.PendingSession
		var marked int64
		if err := rows.Scan(&p.Ref.Runtime, &p.Ref.SessionID, &p.Seq, &marked); err != nil {
			return nil, err
		}
		p.MarkedAt = fromNS(marked)
		out = append(out, p)
	}
	return out, rows.Err()
}

// PendingSeq implements store.PendingStore.
func (s *Store) PendingSeq(ctx context.Context, ref store.SessionRef) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM assembly_pending WHERE runtime = ? AND session_id = ?`,
		ref.Runtime, ref.SessionID).Scan(&seq)
	return seq, err
}

// ClearPending implements store.PendingStore. When a write landed since
// seq was read, the session stays pending, but its mark moves to now: the
// records up to the assembly are done, so the lag restarts.
func (s *Store) ClearPending(ctx context.Context, ref store.SessionRef, seq int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM assembly_pending WHERE runtime = ? AND session_id = ? AND seq = ?`,
		ref.Runtime, ref.SessionID, seq)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.db.ExecContext(ctx, `UPDATE assembly_pending SET marked_ns = ? WHERE runtime = ? AND session_id = ?`,
			time.Now().UnixNano(), ref.Runtime, ref.SessionID)
	}
	return err
}

// PendingStats returns how many sessions await assembly and the oldest
// mark (zero when none).
func (s *Store) PendingStats(ctx context.Context) (int, time.Time, error) {
	var n int
	var oldest int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(marked_ns), 0) FROM assembly_pending`).Scan(&n, &oldest)
	return n, fromNS(oldest), err
}
