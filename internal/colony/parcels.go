package colony

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
)

// Hand-off efficiency (bee-inspired-design §7). In trophallaxis the
// receiver learns the forager's food scent along with the food. A Ligus
// context parcel (key files, decisions, what was ruled out) should let the
// receiving agent start primed instead of rereading the chat; measure it as
// the receiver's first turn after a hand-off, with and without a parcel:
// tokens, tool calls and duration.
//
// A hand-off carries a parcel when swarmwatch.handoff.parcel is "true" on
// the receiving turn's lifecycle events, or on the producing turn's
// (contract).

// AttrHandoffParcel marks a hand-off that carried a context parcel.
const AttrHandoffParcel = "swarmwatch.handoff.parcel"

// ParcelGroup is the receivers' first turns of one group.
type ParcelGroup struct {
	Parcel     bool    `json:"parcel"`
	Handoffs   int     `json:"handoffs"`
	WithTokens int     `json:"with_tokens"` // receiving turns that reported tokens
	MeanTokens float64 `json:"mean_tokens"` // over turns with tokens; -1 when none
	MeanTools  float64 `json:"mean_tool_calls"`
	MeanMS     float64 `json:"mean_duration_ms"`
}

// ReceiverTurn is the first turn after a hand-off.
type ReceiverTurn struct {
	Parcel bool
	Turn   model.Turn
}

// ParcelGroups compares receivers with and without a parcel. Pure.
func ParcelGroups(rs []ReceiverTurn) []ParcelGroup {
	out := []ParcelGroup{{Parcel: false}, {Parcel: true}}
	type acc struct{ tok, tools, ms float64 }
	sums := [2]acc{}
	for _, r := range rs {
		i := 0
		if r.Parcel {
			i = 1
		}
		g := &out[i]
		g.Handoffs++
		if n := r.Turn.Usage.Total(); n > 0 {
			g.WithTokens++
			sums[i].tok += float64(n)
		}
		sums[i].tools += float64(r.Turn.ToolCalls)
		if !r.Turn.Start.IsZero() && r.Turn.End.After(r.Turn.Start) {
			sums[i].ms += float64(r.Turn.End.Sub(r.Turn.Start).Milliseconds())
		}
	}
	for i := range out {
		g := &out[i]
		g.MeanTokens = -1
		if g.WithTokens > 0 {
			g.MeanTokens = sums[i].tok / float64(g.WithTokens)
		}
		if g.Handoffs > 0 {
			g.MeanTools, g.MeanMS = sums[i].tools/float64(g.Handoffs), sums[i].ms/float64(g.Handoffs)
		}
	}
	return out
}

// ParcelReport is the hand-off efficiency view.
type ParcelReport struct {
	Since  time.Time     `json:"since"`
	Now    time.Time     `json:"now"`
	Groups []ParcelGroup `json:"groups"` // without, with
}

// Parcels compares receivers' first turns over [now-window, now].
func (s *Service) Parcels(ctx context.Context, now time.Time, window time.Duration) (ParcelReport, error) {
	if window <= 0 {
		window = s.cfg().Dance.Window.Duration
	}
	since := now.Add(-window)
	rep := ParcelReport{Since: since, Now: now}
	edges, err := s.Store.ColonyEdges(ctx, []model.EdgeKind{model.EdgeHandoff}, since)
	if err != nil {
		return rep, err
	}
	w, err := s.loadWork(ctx, since.Add(-24*time.Hour), now)
	if err != nil {
		return rep, err
	}
	evs, err := s.Store.EventsByName(ctx, []string{rungraph.EventTurnTriggered, rungraph.EventTurnClaimed, rungraph.EventTurnCompleted},
		since.Add(-24*time.Hour), now.Add(time.Nanosecond), 0)
	if err != nil {
		return rep, err
	}
	parcel := map[string]bool{}
	for _, e := range evs {
		if e.Attributes[AttrHandoffParcel] == "true" {
			parcel[e.Attributes[rungraph.AttrTurnID]] = true
		}
	}
	byRun := map[string][]model.Turn{}
	for _, t := range w.turns {
		byRun[t.RunID] = append(byRun[t.RunID], t)
	}
	for _, ts := range byRun {
		sort.Slice(ts, func(i, j int) bool { return ts[i].Start.Before(ts[j].Start) })
	}
	var rs []ReceiverTurn
	for _, e := range edges {
		if e.ReadyAt.IsZero() || e.ClaimedAt.IsZero() || e.ClaimedAt.Before(since) || e.ClaimedAt.After(now) {
			continue
		}
		var up string
		for _, t := range byRun[e.From] {
			if !t.End.IsZero() && !t.End.After(e.ReadyAt) {
				up = t.ID
			}
		}
		for _, t := range byRun[e.To] {
			if t.Open || t.Start.IsZero() || t.Start.Before(e.ReadyAt) {
				continue
			}
			rs = append(rs, ReceiverTurn{Parcel: parcel[t.ID] || parcel[up], Turn: t})
			break
		}
	}
	rep.Groups = ParcelGroups(rs)
	return rep, nil
}

func (s *Service) parcelSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Parcels(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, g := range rep.Groups {
		if g.Handoffs == 0 {
			continue
		}
		l := "without"
		if g.Parcel {
			l = "with"
		}
		out = append(out, metrics.Sample{Name: "swarmwatch_handoff_receiver_tool_calls_mean", Value: g.MeanTools, Labels: []string{l}})
		if g.MeanTokens >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_handoff_receiver_tokens_mean", Value: g.MeanTokens, Labels: []string{l}})
		}
	}
	return out, nil
}
