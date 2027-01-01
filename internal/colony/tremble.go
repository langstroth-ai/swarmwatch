package colony

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Tremble: hand-off wait as the capacity signal (bee-inspired-design §3).
//
// A returning forager's search time for a receiver measures the colony's
// processing capacity against its intake; past a threshold she tremble
// dances, recruiting receivers and stopping recruitment upstream. Here the
// receiver search delay is the wait on handoff, stage and gate edges, from
// "output ready" to "downstream claimed" (model.Edge ReadyAt/ClaimedAt).
//
// Each wait is charged to the station where the work sat:
//
//	gate edge  G → B   the gate G (waiting for approvers)
//	stage edge A → B   stage B (waiting for B to start), unless B is a gate:
//	                   then it is G's arrival, not a wait sample
//	handoff    A → B   agent B (waiting for B to pick it up)
//
// A hand-off still waiting counts with its wait so far: a gate awaiting
// approval, a stage still pending after its dependency ended, a hand-off
// with no claim yet. Edges from a workflow run to its own stages are
// structure, not hand-offs, and are skipped.

// Station kinds.
const (
	StationAgent = "agent"
	StationStage = "stage"
	StationGate  = "gate"
)

// HandoffWait is one hand-off and where it waited.
type HandoffWait struct {
	From      string    `json:"from"`
	To        string    `json:"to"`
	Kind      string    `json:"kind"`
	Station   string    `json:"station"`
	ReadyAt   time.Time `json:"ready_at"`
	ClaimedAt time.Time `json:"claimed_at,omitzero"`
	WaitMS    int64     `json:"wait_ms"`
	Queued    bool      `json:"queued,omitempty"` // still waiting at the evaluation time
}

// Feeder is an upstream station and how much it handed to a station
// recently.
type Feeder struct {
	Station  string `json:"station"`
	Produced int    `json:"produced"`
}

// Station is one place work waits, with its tremble indicator.
type Station struct {
	Station string `json:"station"` // kind:name
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	// Handoffs counts wait samples in the window (claimed and queued).
	Handoffs     int   `json:"handoffs"`
	Queued       int   `json:"queued"`
	MedianWaitMS int64 `json:"median_wait_ms"`
	P90WaitMS    int64 `json:"p90_wait_ms"`
	MaxWaitMS    int64 `json:"max_wait_ms"`
	ThresholdMS  int64 `json:"threshold_ms"`
	// Tremble is the share of hand-offs that waited over the threshold.
	Tremble float64 `json:"tremble"`
	// PeakQueue is the most hand-offs waiting at once during the window.
	PeakQueue int `json:"peak_queue"`
	// Feeders handed work to this station; Produced counts arrivals whose
	// output became ready within the production window.
	Feeders  []Feeder `json:"feeders,omitempty"`
	Produced int      `json:"produced"`
}

// StationOf names the station a run belongs to.
func StationOf(rs store.RunStation) (kind, name string) {
	switch {
	case rs.StageID != "" && rs.StageKind == "gate":
		return StationGate, firstNonEmpty(rs.StageName, rs.StageID)
	case rs.StageID != "":
		return StationStage, firstNonEmpty(rs.StageName, rs.StageID)
	}
	return StationAgent, firstNonEmpty(rs.AgentName, rs.RunID)
}

func stationKey(kind, name string) string { return kind + ":" + name }

func isWorkflowContainer(rs store.RunStation) bool { return rs.WorkflowRunID != "" && rs.StageID == "" }

// HandoffWaits places every hand-off edge at its station and decides
// whether it is still queued at now. Edges whose runs are unknown or that
// have no ready time are skipped. Pure.
func HandoffWaits(edges []model.Edge, runs map[string]store.RunStation, now time.Time) []HandoffWait {
	var out []HandoffWait
	for _, e := range edges {
		from, okF := runs[e.From]
		to, okT := runs[e.To]
		if !okF || !okT || e.ReadyAt.IsZero() || isWorkflowContainer(from) {
			continue
		}
		var st string
		queued := false
		switch e.Kind {
		case model.EdgeGate:
			st = stationKey(StationOf(from))
			queued = from.StageStatus == rungraph.StageAwaitingApproval
		case model.EdgeStage:
			if k, _ := StationOf(to); k == StationGate {
				continue // the gate's arrival, not a wait sample
			}
			st = stationKey(StationOf(to))
			queued = to.StageStatus == rungraph.StagePending
		case model.EdgeHandoff:
			st = stationKey(StationOf(to))
		default:
			continue
		}
		if e.ClaimedAt.IsZero() || e.ClaimedAt.After(now) {
			queued = true
		}
		h := HandoffWait{From: e.From, To: e.To, Kind: string(e.Kind), Station: st, ReadyAt: e.ReadyAt, Queued: queued}
		if queued {
			h.WaitMS = max(now.Sub(e.ReadyAt).Milliseconds(), 0)
		} else {
			h.ClaimedAt = e.ClaimedAt
			h.WaitMS = max(e.ClaimedAt.Sub(e.ReadyAt).Milliseconds(), 0)
		}
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ReadyAt.Equal(out[j].ReadyAt) {
			return out[i].ReadyAt.Before(out[j].ReadyAt)
		}
		return out[i].From+out[i].To < out[j].From+out[j].To
	})
	return out
}

// TrembleOptions tune Stations.
type TrembleOptions struct {
	Since, Now       time.Time
	Threshold        time.Duration
	GateThreshold    time.Duration
	ProductionWindow time.Duration
}

// Stations computes the tremble indicator per station from placed
// hand-offs and the raw edges (for arrivals and feeders). A hand-off
// counts when it was claimed in [Since, Now] or is still queued. Pure.
func Stations(waits []HandoffWait, edges []model.Edge, runs map[string]store.RunStation, o TrembleOptions) []Station {
	by := map[string]*Station{}
	get := func(key string) *Station {
		s := by[key]
		if s == nil {
			kind, name, _ := strings.Cut(key, ":")
			th := o.Threshold
			if kind == StationGate && o.GateThreshold > 0 {
				th = o.GateThreshold
			}
			s = &Station{Station: key, Kind: kind, Name: name, ThresholdMS: th.Milliseconds()}
			by[key] = s
		}
		return s
	}
	samples := map[string][]int64{}
	type interval struct{ a, b time.Time }
	spans := map[string][]interval{}
	for _, w := range waits {
		end := w.ClaimedAt
		if w.Queued {
			end = o.Now
		}
		if end.After(o.Since) && w.ReadyAt.Before(o.Now) {
			spans[w.Station] = append(spans[w.Station], interval{maxTime(w.ReadyAt, o.Since), end})
		}
		if !w.Queued && w.ClaimedAt.Before(o.Since) {
			continue
		}
		s := get(w.Station)
		s.Handoffs++
		if w.Queued {
			s.Queued++
		}
		samples[w.Station] = append(samples[w.Station], w.WaitMS)
	}
	for key, xs := range samples {
		s := by[key]
		s.MedianWaitMS, s.P90WaitMS = percentile(xs, 50), percentile(xs, 90)
		over := 0
		for _, x := range xs {
			s.MaxWaitMS = max(s.MaxWaitMS, x)
			if x > s.ThresholdMS {
				over++
			}
		}
		s.Tremble = float64(over) / float64(len(xs))
	}
	for key, iv := range spans {
		if by[key] == nil {
			continue
		}
		type pt struct {
			t time.Time
			d int
		}
		var pts []pt
		for _, v := range iv {
			pts = append(pts, pt{v.a, +1}, pt{v.b, -1})
		}
		sort.Slice(pts, func(i, j int) bool {
			if !pts[i].t.Equal(pts[j].t) {
				return pts[i].t.Before(pts[j].t)
			}
			return pts[i].d < pts[j].d // a claim at the instant another arrives frees the slot first
		})
		cur := 0
		for _, p := range pts {
			cur += p.d
			by[key].PeakQueue = max(by[key].PeakQueue, cur)
		}
	}
	// Arrivals: hand-off edges into a station's runs (including stage edges
	// into a gate), counted by the upstream station that produced them.
	prodSince := o.Now.Add(-o.ProductionWindow)
	feeders := map[string]map[string]int{}
	for _, e := range edges {
		from, okF := runs[e.From]
		to, okT := runs[e.To]
		if !okF || !okT || isWorkflowContainer(from) || e.ReadyAt.IsZero() {
			continue
		}
		if e.Kind != model.EdgeHandoff && e.Kind != model.EdgeStage && e.Kind != model.EdgeGate {
			continue
		}
		dst := stationKey(StationOf(to))
		if e.ReadyAt.Before(prodSince) || e.ReadyAt.After(o.Now) || by[dst] == nil {
			continue
		}
		if feeders[dst] == nil {
			feeders[dst] = map[string]int{}
		}
		feeders[dst][stationKey(StationOf(from))]++
		by[dst].Produced++
	}
	for dst, fs := range feeders {
		for _, k := range sortedKeys(fs) {
			by[dst].Feeders = append(by[dst].Feeders, Feeder{Station: k, Produced: fs[k]})
		}
		sort.SliceStable(by[dst].Feeders, func(i, j int) bool { return by[dst].Feeders[i].Produced > by[dst].Feeders[j].Produced })
	}
	out := make([]Station, 0, len(by))
	for _, k := range sortedKeys(by) {
		out = append(out, *by[k])
	}
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// TrembleReport is the tremble view: stations and their hand-offs.
type TrembleReport struct {
	Since    time.Time     `json:"since"`
	Now      time.Time     `json:"now"`
	Stations []Station     `json:"stations"`
	Handoffs []HandoffWait `json:"handoffs"`
	// StaleAbandoned counts Ligus proposals created in the window that were
	// dismissed without a decision: work that went stale in a queue
	// (bee-inspired-design §22 E4).
	StaleAbandoned int `json:"stale_abandoned_proposals"`
}

var handoffKinds = []model.EdgeKind{model.EdgeHandoff, model.EdgeStage, model.EdgeGate}

// Tremble computes the tremble view over [now-window, now] (window 0 =
// the configured window).
func (s *Service) Tremble(ctx context.Context, now time.Time, window time.Duration) (TrembleReport, error) {
	return s.tremble(ctx, now, window, 0)
}

// tremble is Tremble with an optional threshold override for every station
// (a bottleneck rule's wait).
func (s *Service) tremble(ctx context.Context, now time.Time, window, threshold time.Duration) (TrembleReport, error) {
	c := s.cfg().Tremble
	if window <= 0 {
		window = c.Window.Duration
	}
	if threshold > 0 {
		c.Threshold, c.GateThreshold = dur(threshold), dur(threshold)
	}
	since := now.Add(-window)
	rep := TrembleReport{Since: since, Now: now, Stations: []Station{}, Handoffs: []HandoffWait{}}
	edges, err := s.Store.ColonyEdges(ctx, handoffKinds, since.Add(-c.ProductionWindow.Duration))
	if err != nil {
		return rep, err
	}
	ids := map[string]bool{}
	for _, e := range edges {
		ids[e.From], ids[e.To] = true, true
	}
	runs, err := s.Store.RunStations(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	waits := HandoffWaits(edges, runs, now)
	rep.Stations = Stations(waits, edges, runs, TrembleOptions{Since: since, Now: now, Threshold: c.Threshold.Duration,
		GateThreshold: c.GateThreshold.Duration, ProductionWindow: c.ProductionWindow.Duration})
	for _, w := range waits {
		if w.Queued || !w.ClaimedAt.Before(since) {
			rep.Handoffs = append(rep.Handoffs, w)
		}
	}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{Since: since})
	if err != nil {
		return rep, err
	}
	for _, p := range props {
		if p.Dismissed && p.DecidedAt.IsZero() {
			rep.StaleAbandoned++
		}
	}
	return rep, nil
}

// Bottleneck is a two-sided capacity verdict on a station: add receivers
// here, slow the feeders down.
type Bottleneck struct {
	Station Station `json:"station"`
	Summary string  `json:"summary"`
}

// BottleneckSummary words a station's verdict the way the alert reads:
// where to add capacity and where to slow down.
func BottleneckSummary(st Station) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s is the bottleneck: median wait %s, %d queued (peak %d), %.0f%% of hand-offs waited over %s",
		st.Kind, st.Name, time.Duration(st.MedianWaitMS)*time.Millisecond, st.Queued, st.PeakQueue, 100*st.Tremble,
		time.Duration(st.ThresholdMS)*time.Millisecond)
	if st.Produced > 0 {
		var fs []string
		for _, f := range st.Feeders {
			fs = append(fs, fmt.Sprintf("%s %d", f.Station, f.Produced))
		}
		fmt.Fprintf(&b, "; feeders produced %d more recently (%s): slow them down", st.Produced, strings.Join(fs, ", "))
	}
	b.WriteString("; add capacity at " + st.Name)
	return b.String()
}

func (s *Service) trembleSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Tremble(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, st := range rep.Stations {
		l := []string{st.Station, st.Kind}
		out = append(out,
			metrics.Sample{Name: "swarmwatch_handoff_wait_p50_seconds", Value: float64(st.MedianWaitMS) / 1000, Labels: l},
			metrics.Sample{Name: "swarmwatch_handoff_wait_p90_seconds", Value: float64(st.P90WaitMS) / 1000, Labels: l},
			metrics.Sample{Name: "swarmwatch_handoff_queued", Value: float64(st.Queued), Labels: l},
			metrics.Sample{Name: "swarmwatch_handoff_peak_queue", Value: float64(st.PeakQueue), Labels: l},
			metrics.Sample{Name: "swarmwatch_tremble_ratio", Value: st.Tremble, Labels: l},
			metrics.Sample{Name: "swarmwatch_handoff_produced", Value: float64(st.Produced), Labels: l},
		)
	}
	return out, nil
}
