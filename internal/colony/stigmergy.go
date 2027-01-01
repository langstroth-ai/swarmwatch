package colony

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Inferred stigmergic edges (bee-inspired-design §8): agents coordinate
// through the shared artefact, not only by messages. When agent B changes a
// file within Within of agent A's change and the run graph has no edge
// between their runs, B's run gets an inferred edge of kind stigmergy from
// A's (rendered dashed, like every inferred edge).
//
// Sources report changes as swarmwatch.workspace.touch events carrying an
// opaque swarmwatch.file.key (docs/spike/colony-contracts.md); redaction
// re-keys it with the install salt, so no path is ever stored.

// Touch contract.
const (
	EventTouch   = "swarmwatch.workspace.touch"
	AttrFileKey  = "swarmwatch.file.key"
	AttrTouchOp  = "swarmwatch.touch.kind" // edit | create | delete
	AttrRepoKey  = "swarmwatch.repo.key"
	maxStigConf  = 0.9
	stigmergyWhy = "changed %d file(s) the other agent had changed within %s, no explicit hand-off"
)

// Touch is one change to a workspace file by a run.
type Touch struct {
	RunID string
	Agent string
	Key   string
	Time  time.Time
}

// StigmergyEdge is an inferred edge with the files behind it.
type StigmergyEdge struct {
	model.Edge
	FromAgent string `json:"from_agent"`
	ToAgent   string `json:"to_agent"`
	Files     int    `json:"files"`
}

// InferStigmergy pairs touches of the same key by different agents within
// `within`, skipping run pairs in `linked` (an explicit edge either way).
// Each touch pairs with the latest earlier touch of its key by another
// agent. Confidence is 1 - 0.5^files, capped at 0.9. Pure.
func InferStigmergy(touches []Touch, linked map[[2]string]bool, within time.Duration) []StigmergyEdge {
	ts := append([]Touch(nil), touches...)
	sort.SliceStable(ts, func(i, j int) bool { return ts[i].Time.Before(ts[j].Time) })
	last := map[string][]Touch{} // key → touches so far
	type acc struct {
		e     StigmergyEdge
		files map[string]bool
	}
	by := map[[2]string]*acc{}
	for _, b := range ts {
		prev := last[b.Key]
		for i := len(prev) - 1; i >= 0; i-- {
			a := prev[i]
			if b.Time.Sub(a.Time) > within {
				break
			}
			if a.Agent == b.Agent || a.RunID == b.RunID {
				continue
			}
			if linked[[2]string{a.RunID, b.RunID}] || linked[[2]string{b.RunID, a.RunID}] {
				break
			}
			k := [2]string{a.RunID, b.RunID}
			x := by[k]
			if x == nil {
				x = &acc{e: StigmergyEdge{Edge: model.Edge{From: a.RunID, To: b.RunID, Kind: model.EdgeStigmergy,
					Evidence: model.EvidenceInferred, ReadyAt: a.Time, ClaimedAt: b.Time}, FromAgent: a.Agent, ToAgent: b.Agent},
					files: map[string]bool{}}
				by[k] = x
			}
			x.files[b.Key] = true
			if b.Time.Before(x.e.ClaimedAt) {
				x.e.ClaimedAt = b.Time
			}
			if a.Time.Before(x.e.ReadyAt) {
				x.e.ReadyAt = a.Time
			}
			break
		}
		last[b.Key] = append(prev, b)
	}
	out := make([]StigmergyEdge, 0, len(by))
	for _, x := range by {
		e := x.e
		e.Files = len(x.files)
		e.Confidence = math.Min(maxStigConf, 1-math.Pow(0.5, float64(e.Files)))
		e.Reason = fmt.Sprintf(stigmergyWhy, e.Files, within)
		e.WaitMS = max(e.ClaimedAt.Sub(e.ReadyAt).Milliseconds(), 0)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].To < out[j].To
	})
	return out
}

// StigmergyReport is the inferred-stigmergy view.
type StigmergyReport struct {
	Since   time.Time       `json:"since"`
	Now     time.Time       `json:"now"`
	Within  string          `json:"within"`
	Touches int             `json:"touches"`
	Edges   []StigmergyEdge `json:"edges"`
}

// Stigmergy infers stigmergic edges from touches in [now-window, now].
func (s *Service) Stigmergy(ctx context.Context, now time.Time, window time.Duration) (StigmergyReport, error) {
	c := s.cfg().Stigmergy
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	rep := StigmergyReport{Since: since, Now: now, Within: c.Within.String(), Edges: []StigmergyEdge{}}
	evs, err := s.Store.EventsByName(ctx, []string{EventTouch}, since, now.Add(time.Nanosecond), 0)
	if err != nil || len(evs) == 0 {
		return rep, err
	}
	turnRun := map[string]string{}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: since.Add(-24 * time.Hour), Until: now.Add(time.Nanosecond), Limit: 10000})
	if err != nil {
		return rep, err
	}
	for _, t := range turns {
		turnRun[t.ID] = t.RunID
	}
	var touches []Touch
	ids := map[string]bool{}
	for _, e := range evs {
		key := e.Attributes[AttrFileKey]
		run := firstNonEmpty(turnRun[e.Attributes[rungraph.AttrTurnID]], e.RunID) // the turn is more specific than the session's run
		if key == "" || run == "" {
			continue
		}
		ids[run] = true
		touches = append(touches, Touch{RunID: run, Key: key, Time: e.Time})
	}
	rep.Touches = len(touches)
	runs, err := s.Store.RunStations(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	for i := range touches {
		touches[i].Agent = firstNonEmpty(runs[touches[i].RunID].AgentName, touches[i].RunID)
	}
	edges, err := s.Store.EdgesTouching(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	linked := map[[2]string]bool{}
	for _, e := range edges {
		linked[[2]string{e.From, e.To}] = true
	}
	rep.Edges = InferStigmergy(touches, linked, c.Within.Duration)
	return rep, nil
}

func (s *Service) stigmergySamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Stigmergy(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	n := map[[2]string]int{}
	for _, e := range rep.Edges {
		n[[2]string{e.FromAgent, e.ToAgent}]++
	}
	var out []metrics.Sample
	for k, v := range n {
		out = append(out, metrics.Sample{Name: "swarmwatch_stigmergy_edges", Value: float64(v), Labels: []string{k[0], k[1]}})
	}
	return out, nil
}
