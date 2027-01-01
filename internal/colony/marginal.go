package colony

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Marginal value per run (bee-inspired-design §15). Charnov's marginal
// value theorem: leave a patch when its gain rate drops to the
// environment's average. For each long run, cumulative useful output is
// set against cumulative cost; a run whose rate over its last Tail is below
// the colony average for its task class is flagged ("this agent should have
// left the patch 40 minutes ago"), the most common runaway-cost pattern.
//
// Output units: accepted proposals (decided on the run), succeeded agent
// stages, and swarmwatch.progress events with swarmwatch.progress.units
// (contract: tests newly passing, a converged diff). Cost is a uniform
// consumption measure: per ledger row, the larger of spend and
// API-equivalent value, so subscription and metered runs compare.

// Progress contract.
const (
	EventProgress      = "swarmwatch.progress"
	AttrProgressUnits  = "swarmwatch.progress.units"
	AttrProgressReason = "swarmwatch.progress.kind" // tests_passing | diff_converged | ...
)

// Gain is one unit (or several) of useful output at a time.
type Gain struct {
	T     time.Time
	Units float64
}

// Spend is consumption at a time.
type Spend struct {
	T   time.Time
	USD float64
}

// CurvePoint is one point of a run's cumulative curve.
type CurvePoint struct {
	T      time.Time `json:"t"`
	Cost   float64   `json:"cost_usd"`
	Output float64   `json:"output"`
}

// RunValue is one run's marginal-value verdict.
type RunValue struct {
	RunID       string       `json:"run_id"`
	Agent       string       `json:"agent"`
	TaskClass   string       `json:"task_class"`
	Start       time.Time    `json:"start"`
	End         time.Time    `json:"end"`
	Open        bool         `json:"open"`
	CostUSD     float64      `json:"cost_usd"`
	Output      float64      `json:"output"`
	Rate        float64      `json:"rate"`        // output per USD over the whole run
	TailRate    float64      `json:"tail_rate"`   // output per USD over the last Tail; -1 when nothing was spent in it
	ColonyRate  float64      `json:"colony_rate"` // the task class average
	Flagged     bool         `json:"flagged"`     // tail rate below the colony average
	LastGain    time.Time    `json:"last_gain,omitzero"`
	SinceGainMS int64        `json:"since_gain_ms"` // end (or now) minus the last gain; the "should have left" time
	SpentSince  float64      `json:"spent_since_gain_usd"`
	Curve       []CurvePoint `json:"curve"`
}

// RunCurve builds the cumulative curve and the tail verdict for one run.
// end is the run's end (or now when open). Pure.
func RunCurve(gains []Gain, spends []Spend, start, end time.Time, tail time.Duration, colonyRate float64) RunValue {
	sort.Slice(gains, func(i, j int) bool { return gains[i].T.Before(gains[j].T) })
	sort.Slice(spends, func(i, j int) bool { return spends[i].T.Before(spends[j].T) })
	v := RunValue{Start: start, End: end, ColonyRate: colonyRate, TailRate: -1, Curve: []CurvePoint{}}
	tailFrom := end.Add(-tail)
	var tailCost, tailOut float64
	i, j := 0, 0
	for i < len(gains) || j < len(spends) {
		if j < len(spends) && (i >= len(gains) || !spends[j].T.After(gains[i].T)) {
			s := spends[j]
			v.CostUSD += s.USD
			if !s.T.Before(tailFrom) {
				tailCost += s.USD
			}
			v.SpentSince += s.USD
			v.Curve = append(v.Curve, CurvePoint{s.T, v.CostUSD, v.Output})
			j++
			continue
		}
		g := gains[i]
		v.Output += g.Units
		if !g.T.Before(tailFrom) {
			tailOut += g.Units
		}
		v.LastGain, v.SpentSince = g.T, 0
		v.Curve = append(v.Curve, CurvePoint{g.T, v.CostUSD, v.Output})
		i++
	}
	if v.CostUSD > 0 {
		v.Rate = v.Output / v.CostUSD
	}
	if tailCost > 0 {
		v.TailRate = tailOut / tailCost
		v.Flagged = v.TailRate < colonyRate
	}
	from := firstNonZeroTime(v.LastGain, start)
	v.SinceGainMS = max(end.Sub(from).Milliseconds(), 0)
	return v
}

// MarginalReport is the marginal-value view.
type MarginalReport struct {
	Since time.Time `json:"since"`
	Now   time.Time `json:"now"`
	Tail  string    `json:"tail"`
	// ColonyRates is output per USD per task class over the window.
	ColonyRates map[string]float64 `json:"colony_rates"`
	Runs        []RunValue         `json:"runs"`
}

// MarginalValue computes curves for runs at least MinDuration long with
// activity in [now-window, now].
func (s *Service) MarginalValue(ctx context.Context, now time.Time, window time.Duration) (MarginalReport, error) {
	c := s.cfg().Marginal
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	rep := MarginalReport{Since: since, Now: now, Tail: c.Tail.String(), ColonyRates: map[string]float64{}, Runs: []RunValue{}}
	rows, err := s.Store.EffectiveLedger(ctx, store.LedgerFilter{From: since, To: now})
	if err != nil {
		return rep, err
	}
	spends := map[string][]Spend{}
	for _, r := range rows {
		if r.RunID == "" || r.Bucket == model.BucketIdle {
			continue
		}
		spends[r.RunID] = append(spends[r.RunID], Spend{r.Start, max(r.AmountUSD, r.APIEquivUSD)})
	}
	gains := map[string][]Gain{}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{})
	if err != nil {
		return rep, err
	}
	in := func(t time.Time) bool { return !t.IsZero() && !t.Before(since) && !t.After(now) }
	for _, p := range props {
		if (p.Status == "approved" || p.Status == "applied") && in(p.DecidedAt) {
			gains[p.RunID] = append(gains[p.RunID], Gain{p.DecidedAt, 1})
		}
	}
	evs, err := s.Store.EventsByName(ctx, []string{EventProgress}, since, now, 0)
	if err != nil {
		return rep, err
	}
	for _, e := range evs {
		u, err := strconv.ParseFloat(e.Attributes[AttrProgressUnits], 64)
		if err != nil || u <= 0 || u > 1e6 || e.RunID == "" {
			continue
		}
		gains[e.RunID] = append(gains[e.RunID], Gain{e.Time, u})
	}
	ids := map[string]bool{}
	for id := range spends {
		ids[id] = true
	}
	idx, err := s.Store.RunIndex(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	classes, err := s.Store.RunAttrValues(ctx, AttrTaskClass, since)
	if err != nil {
		return rep, err
	}
	classOf := func(run string) string { return firstNonEmpty(classes[run], ClassAny) }
	type tot struct{ out, cost float64 }
	byClass := map[string]*tot{}
	for run, ss := range spends {
		t := byClass[classOf(run)]
		if t == nil {
			t = &tot{}
			byClass[classOf(run)] = t
		}
		for _, s := range ss {
			t.cost += s.USD
		}
		for _, g := range gains[run] {
			t.out += g.Units
		}
	}
	for k, t := range byClass {
		if t.cost > 0 {
			rep.ColonyRates[k] = t.out / t.cost
		}
	}
	for _, id := range sortedKeys(ids) {
		r, ok := idx[id]
		if !ok {
			continue
		}
		open := r.Status == model.RunOpen || r.Status == model.RunStalled
		end := r.End
		if open || end.After(now) {
			end = now
		}
		if end.Sub(r.Start) < c.MinDuration.Duration {
			continue
		}
		v := RunCurve(gains[id], spends[id], r.Start, end, c.Tail.Duration, rep.ColonyRates[classOf(id)])
		v.RunID, v.Agent, v.TaskClass, v.Open = id, r.AgentName, classOf(id), open
		rep.Runs = append(rep.Runs, v)
	}
	return rep, nil
}

func (s *Service) observeMarginal(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.MarginalValue(ctx, now, r.Window.Duration)
	if err != nil {
		return nil, err
	}
	var out []alert.Observation
	for _, v := range rep.Runs {
		if !v.Open {
			continue // only runs still burning can still leave the patch
		}
		out = append(out, alert.Observation{Labels: map[string]string{"run_id": v.RunID, "agent": v.Agent},
			Value: v.TailRate, Active: v.Flagged && v.SpentSince >= r.Threshold,
			Summary: fmt.Sprintf("run %s (%s, %s): %.2f output per $ over the last %s against a colony average of %.2f; $%.2f spent since its last useful output %s ago: it should have left the patch",
				v.RunID, orDash(v.Agent), v.TaskClass, max(v.TailRate, 0), rep.Tail, v.ColonyRate, v.SpentSince,
				time.Duration(v.SinceGainMS)*time.Millisecond)})
	}
	return out, nil
}

func (s *Service) marginalSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.MarginalValue(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for k, v := range rep.ColonyRates {
		out = append(out, metrics.Sample{Name: "swarmwatch_colony_output_per_usd", Value: v, Labels: []string{k}})
	}
	n := 0
	for _, v := range rep.Runs {
		if v.Flagged && v.Open {
			n++
		}
	}
	return append(out, metrics.Sample{Name: "swarmwatch_runs_past_patch", Value: float64(n)}), nil
}
