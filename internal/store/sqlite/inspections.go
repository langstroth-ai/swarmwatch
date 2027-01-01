package sqlite

import (
	"context"
	"encoding/json"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var _ store.InspectionStore = (*Store)(nil)

// RecordInspection implements store.InspectionStore.
func (s *Store) RecordInspection(ctx context.Context, in store.Inspection) error {
	tiles, err := json.Marshal(in.Tiles)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO inspections (id, at_ns, note, tiles) VALUES (?,?,?,?)`, in.ID, ns(in.At), in.Note,
		string(tiles))
	return err
}

// Inspections implements store.InspectionStore.
func (s *Store) Inspections(ctx context.Context, limit int) ([]store.Inspection, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, at_ns, note, tiles FROM inspections ORDER BY at_ns DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Inspection
	for rows.Next() {
		var in store.Inspection
		var at int64
		var tiles string
		if err := rows.Scan(&in.ID, &at, &in.Note, &tiles); err != nil {
			return nil, err
		}
		in.At = fromNS(at)
		_ = json.Unmarshal([]byte(tiles), &in.Tiles)
		out = append(out, in)
	}
	return out, rows.Err()
}
