package sqlite

import (
	"context"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var _ store.InferenceStore = (*Store)(nil)

// InferenceCalls implements store.InferenceStore.
func (s *Store) InferenceCalls(ctx context.Context, f store.InferenceCallFilter) ([]model.Span, error) {
	q := `SELECT ` + spanCols + ` FROM spans WHERE session_id = ''
		AND (kind = 'chat' OR json_extract(attrs, '$."gen_ai.operation.name"') IS NOT NULL)`
	var args []any
	skip := append(append([]string(nil), store.AgentRuntimes...), store.TestRuntimes...)
	q += ` AND runtime NOT IN (?` + strings.Repeat(",?", len(skip)-1) + `)`
	for _, r := range skip {
		args = append(args, r)
	}
	if !f.Since.IsZero() {
		q += ` AND start_ns >= ?`
		args = append(args, f.Since.UnixNano())
	}
	if !f.Until.IsZero() {
		q += ` AND start_ns < ?`
		args = append(args, f.Until.UnixNano())
	}
	if len(f.TraceIDs) > 0 {
		q += ` AND trace_id IN (?` + strings.Repeat(",?", len(f.TraceIDs)-1) + `)`
		for _, t := range f.TraceIDs {
			args = append(args, t)
		}
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 2000
	}
	q += ` ORDER BY start_ns DESC LIMIT ?`
	args = append(args, min(limit, 10000))
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return scanSpans(rows)
}
