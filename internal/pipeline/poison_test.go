package pipeline_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

var poison = store.SessionRef{Runtime: "aaa", SessionID: "poison"}

// poisonStore fails to read one session, as a corrupt or pathological
// session would.
type poisonStore struct{ *sqlite.Store }

func (p poisonStore) SessionRecords(ctx context.Context, ref store.SessionRef) ([]model.Span, []model.Event, []string, error) {
	if ref == poison {
		return nil, nil, nil, errors.New("cannot assemble this session")
	}
	return p.Store.SessionRecords(ctx, ref)
}

// The persisted assembly queue makes a session that cannot be assembled
// permanent: it is recovered on every start. It must not block the
// sessions queued with it, or one bad session stops assembly for good
// (it used to stop the whole batch at the first error, on every tick and
// every restart).
func TestPoisonSessionDoesNotBlockOthers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sw.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Oldest mark: it is first in the recovered queue.
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO assembly_pending (runtime, session_id, seq, marked_ns) VALUES (?, ?, 1, 1)`,
		poison.Runtime, poison.SessionID); err != nil {
		t.Fatal(err)
	}
	ws := poisonStore{st}
	p := pipeline.New(ws, redact.Policy{Salt: "test"}, nil)
	p.Queue, p.Calibration = st, st
	p.Debounce = time.Hour
	if err := ingest.ReplayFile(ctx, testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents), p); err != nil {
		t.Fatal(err)
	}

	for _, debounce := range []time.Duration{0, time.Millisecond} {
		p2 := pipeline.New(ws, redact.Policy{Salt: "test"}, nil)
		p2.Queue, p2.Calibration = st, st
		p2.Debounce = debounce
		_, _ = p2.Recover(ctx)
		if debounce > 0 {
			_ = p2.Flush(ctx)
		}
		if got := rootIDs(t, st); len(got) == 0 {
			t.Fatalf("debounce %v: no runs assembled: one failing session blocked the rest", debounce)
		}
		left, _ := st.PendingSessions(ctx)
		if len(left) != 1 || left[0].Ref != poison {
			t.Fatalf("debounce %v: pending = %v, want only the poison session", debounce, left)
		}
		if debounce > 0 && p2.Pending() != 1 {
			t.Fatalf("pending in memory = %d, want only the failing session kept for retry", p2.Pending())
		}
	}
}
