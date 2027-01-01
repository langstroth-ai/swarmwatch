package colony

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Hand-off edges with quality (bee-inspired-design §2): which hand-offs
// actually pay? Each handoff edge is annotated with the upstream outcome
// (the producer's last turn that ended by the time the output was ready)
// and the downstream outcome (the receiver's first turn that started at or
// after it), and the downstream turn's cost is what the hand-off added.
// Cells are keyed by station names (agent, or stage for workflow runs).

// HandoffCell is one row of the hand-off matrix.
type HandoffCell struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
	// Upstream and downstream success rates over the hand-offs whose turn
	// outcome is known (-1 when none is).
	UpstreamKnown     int     `json:"upstream_known"`
	UpstreamSuccess   float64 `json:"upstream_success_rate"`
	DownstreamKnown   int     `json:"downstream_known"`
	DownstreamSuccess float64 `json:"downstream_success_rate"`
	AddedCostUSD      float64 `json:"added_cost_usd"`
	MeanAddedCostUSD  float64 `json:"mean_added_cost_usd"`
	MedianWaitMS      int64   `json:"median_wait_ms"`
}

// HandoffMatrix builds the matrix from hand-off edges claimed in
// [since, now]. Pure.
func (w *workData) handoffMatrix(edges []model.Edge, since, now time.Time) []HandoffCell {
	turnsByRun := map[string][]model.Turn{}
	for _, t := range w.turns {
		turnsByRun[t.RunID] = append(turnsByRun[t.RunID], t)
	}
	for _, ts := range turnsByRun {
		sort.Slice(ts, func(i, j int) bool { return ts[i].Start.Before(ts[j].Start) })
	}
	type acc struct {
		HandoffCell
		upOK, downOK int
		waits        []int64
	}
	by := map[[2]string]*acc{}
	for _, e := range edges {
		if e.Kind != model.EdgeHandoff || e.ReadyAt.IsZero() || e.ClaimedAt.IsZero() ||
			e.ClaimedAt.Before(since) || e.ClaimedAt.After(now) {
			continue
		}
		from, okF := w.runs[e.From]
		to, okT := w.runs[e.To]
		if !okF || !okT {
			continue
		}
		_, fn := StationOf(from)
		_, tn := StationOf(to)
		k := [2]string{fn, tn}
		a := by[k]
		if a == nil {
			a = &acc{HandoffCell: HandoffCell{From: fn, To: tn}}
			by[k] = a
		}
		a.Count++
		a.waits = append(a.waits, max(e.ClaimedAt.Sub(e.ReadyAt).Milliseconds(), 0))
		var up *model.Turn
		for i, t := range turnsByRun[e.From] {
			if !t.End.IsZero() && !t.End.After(e.ReadyAt) {
				up = &turnsByRun[e.From][i]
			}
		}
		if up != nil {
			if s, ok := turnSuccess(up.Outcome); ok {
				a.UpstreamKnown++
				a.upOK += int(s)
			}
		}
		for _, t := range turnsByRun[e.To] {
			if t.Start.IsZero() || t.Start.Before(e.ReadyAt) {
				continue
			}
			if s, ok := turnSuccess(t.Outcome); ok && !t.Open {
				a.DownstreamKnown++
				a.downOK += int(s)
			}
			a.AddedCostUSD += w.costOfTurn(t)
			break
		}
	}
	out := make([]HandoffCell, 0, len(by))
	for _, a := range by {
		c := a.HandoffCell
		c.UpstreamSuccess, c.DownstreamSuccess = -1, -1
		if c.UpstreamKnown > 0 {
			c.UpstreamSuccess = float64(a.upOK) / float64(c.UpstreamKnown)
		}
		if c.DownstreamKnown > 0 {
			c.DownstreamSuccess = float64(a.downOK) / float64(c.DownstreamKnown)
		}
		c.MeanAddedCostUSD = c.AddedCostUSD / float64(c.Count)
		c.MedianWaitMS = percentile(a.waits, 50)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].To < out[j].To
	})
	return out
}

// HandoffReport is the hand-off matrix view.
type HandoffReport struct {
	Since time.Time     `json:"since"`
	Now   time.Time     `json:"now"`
	Cells []HandoffCell `json:"cells"`
}

// Handoffs computes the hand-off matrix over [now-window, now] (window 0 =
// the dance window).
func (s *Service) Handoffs(ctx context.Context, now time.Time, window time.Duration) (HandoffReport, error) {
	if window <= 0 {
		window = s.cfg().Dance.Window.Duration
	}
	since := now.Add(-window)
	rep := HandoffReport{Since: since, Now: now, Cells: []HandoffCell{}}
	edges, err := s.Store.ColonyEdges(ctx, []model.EdgeKind{model.EdgeHandoff}, since)
	if err != nil {
		return rep, err
	}
	// The producer's turns may predate the window: load from the earliest
	// ready time.
	from := since
	for _, e := range edges {
		if !e.ReadyAt.IsZero() && e.ReadyAt.Before(from) {
			from = e.ReadyAt
		}
	}
	w, err := s.loadWork(ctx, from.Add(-24*time.Hour), now)
	if err != nil {
		return rep, err
	}
	ids := map[string]bool{}
	for _, e := range edges {
		ids[e.From], ids[e.To] = true, true
	}
	more, err := s.Store.RunStations(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	for k, v := range more {
		w.runs[k] = v
	}
	rep.Cells = w.handoffMatrix(edges, since, now)
	return rep, nil
}

func (s *Service) handoffSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Handoffs(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, c := range rep.Cells {
		l := []string{c.From, c.To}
		out = append(out,
			metrics.Sample{Name: "swarmwatch_handoff_matrix_count", Value: float64(c.Count), Labels: l},
			metrics.Sample{Name: "swarmwatch_handoff_matrix_added_cost_usd", Value: c.AddedCostUSD, Labels: l})
		if c.DownstreamSuccess >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_handoff_matrix_downstream_success_ratio", Value: c.DownstreamSuccess, Labels: l})
		}
	}
	return out, nil
}
