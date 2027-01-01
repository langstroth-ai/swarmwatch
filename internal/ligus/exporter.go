package ligus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Writer receives normalised records; *pipeline.Pipeline implements it
// (redaction, store, run-graph assembly).
type Writer interface {
	Write(ctx context.Context, b model.Batch) error
}

// RunLister lists runs; store.Store implements it. It is used to join
// Ligus turns to the runtimes' own OTel sessions.
type RunLister interface {
	ListRuns(ctx context.Context, f store.RunFilter) ([]store.RunSummary, error)
}

// Exporter reads Ligus's facts export into swarmwatch. Each Step reads
// what the source has after the persisted position, maps it, writes the
// records through Out, and then upserts the entity rows and saves the
// position and mapper state in one transaction. A read that fails (an
// unknown schema, a bad line, a failed export) commits nothing: the mapper
// is restored from the checkpoint and the same facts are read again next
// time. A crash between the write and the checkpoint replays the read,
// which is a no-op for spans and events (both are written idempotently).
type Exporter struct {
	Source Source
	Out    Writer
	Store  store.LigusStore
	Runs   RunLister // optional: enables the turn ↔ runtime OTel join
	Mapper *Mapper
	Now    func() time.Time
	Log    *slog.Logger

	JoinWindow time.Duration // how far back turns are (re)joined (default 1 h)
	JoinSlack  time.Duration // join tolerance around a turn (default 30 s)
	JoinEvery  time.Duration // how often the join runs (default 30 s)

	loaded   bool
	state    []byte // the last committed mapper state
	lastJoin time.Time
}

func (x *Exporter) now() time.Time {
	if x.Now != nil {
		return x.Now()
	}
	return time.Now()
}

func (x *Exporter) log() *slog.Logger {
	if x.Log != nil {
		return x.Log
	}
	return slog.Default()
}

// Position returns where the next read resumes.
func (x *Exporter) Position() Position { return x.Mapper.Position() }

func (x *Exporter) load(ctx context.Context) error {
	if x.loaded {
		return nil
	}
	if x.Mapper == nil {
		x.Mapper = NewMapper(MapperConfig{})
	}
	_, state, err := x.Store.LigusCheckpoint(ctx, x.Source.Name())
	if err != nil {
		return err
	}
	if err := x.Mapper.UnmarshalState(state); err != nil {
		x.log().Warn("ligus: discarding unreadable checkpoint state; reading the facts from the start", "err", err)
		state = nil
		_ = x.Mapper.UnmarshalState(nil)
	}
	x.state, x.loaded = state, true
	return nil
}

// rollback restores the mapper to the last committed state.
func (x *Exporter) rollback() {
	if err := x.Mapper.UnmarshalState(x.state); err != nil {
		_ = x.Mapper.UnmarshalState(nil)
	}
}

// Step reads the source once and returns the number of facts read.
func (x *Exporter) Step(ctx context.Context) (int, error) {
	if err := x.load(ctx); err != nil {
		return 0, err
	}
	n := 0
	cursor := ""
	now := x.now()
	prev := x.Mapper.Position()
	pos, err := x.Source.Read(ctx, prev, func(line []byte) error {
		f, err := DecodeFact(line)
		if err != nil {
			return err // fail closed: nothing from this read is committed
		}
		f.ClampFuture(now)
		if f.Kind == FactCursor {
			// The cursor is saved and becomes the next export's --since:
			// anything but a Ligus cursor fails the read.
			if c := f.str("ligus.cursor"); !ValidCursor(c) {
				return fmt.Errorf("ligus facts: malformed cursor %q", truncate(c, 64))
			}
		}
		n++
		if c := x.Mapper.Apply(f); c != "" {
			cursor = c
		}
		return nil
	})
	if err != nil {
		x.rollback()
		return 0, err
	}
	if cursor != "" {
		pos.Cursor = cursor
	}
	x.Mapper.SetPosition(pos)
	x.Mapper.EndRead()
	// Each read is the whole of what the source had: the mapper is caught
	// up, so wall time can finalise replies that stopped growing.
	x.Mapper.Sweep(x.now())
	batch, upd := x.Mapper.Take()
	if err := x.Out.Write(ctx, batch); err != nil {
		x.rollback()
		return 0, fmt.Errorf("write records: %w", err)
	}
	state, err := x.Mapper.MarshalState()
	if err != nil {
		x.rollback()
		return 0, err
	}
	finished := false
	for _, t := range upd.Turns {
		finished = finished || !t.CompletedAt.IsZero()
	}
	if upd.Empty() && len(batch.Spans)+len(batch.Events) == 0 && pos == prev {
		// Nothing new (an export with only its cursor line): skip the write.
		x.state = state
		return n, nil
	}
	if err := x.Store.ApplyLigus(ctx, x.Source.Name(), int64(n), state, upd); err != nil {
		x.rollback()
		return 0, fmt.Errorf("checkpoint: %w", err)
	}
	x.state = state
	if x.Runs != nil {
		// After the turns are stored: join the ones that just finished, and
		// every JoinEvery re-join recent turns for late runtime telemetry.
		hints, err := x.join(ctx, finished)
		if err != nil {
			x.log().Warn("ligus: join with runtime telemetry failed", "err", err)
		} else if len(hints) > 0 {
			if err := x.Store.ApplyLigus(ctx, x.Source.Name(), int64(n), state, store.LigusUpdate{Edges: hints}); err != nil {
				return n, fmt.Errorf("join hints: %w", err)
			}
		}
	}
	return n, nil
}

func (x *Exporter) join(ctx context.Context, force bool) ([]store.LigusEdgeHint, error) {
	now := x.now()
	every := x.JoinEvery
	if every <= 0 {
		every = 30 * time.Second
	}
	if !force && !x.lastJoin.IsZero() && now.Sub(x.lastJoin) < every {
		return nil, nil
	}
	x.lastJoin = now
	window, slack := x.JoinWindow, x.JoinSlack
	if window <= 0 {
		window = time.Hour
	}
	if slack <= 0 {
		slack = 30 * time.Second
	}
	since := now.Add(-window)
	turns, err := x.Store.LigusTurns(ctx, store.LigusFilter{Since: since})
	if err != nil || len(turns) == 0 {
		return nil, err
	}
	var runs []model.Run
	seen := map[string]bool{}
	for _, t := range turns {
		rt := runtimeOf(t.RuntimeID)
		if t.RuntimeID == "" || seen[rt] {
			continue
		}
		seen[rt] = true
		rs, err := x.Runs.ListRuns(ctx, store.RunFilter{RootsOnly: true, Runtime: rt, Since: since.Add(-slack), Limit: 1000})
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			runs = append(runs, r.Run)
		}
	}
	return JoinTurns(turns, runs, slack), nil
}

// Run reads the source every interval until ctx is done. It stops with an
// error on an unknown facts schema.
func (x *Exporter) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	for {
		if _, err := x.Step(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, ErrUnknownSchema) {
				return err // a newer Ligus: stop rather than guess
			}
			x.log().Error("ligus facts read", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
