package colony

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Delayed-damage tracking (bee-inspired-design §13). Pupae reared a degree
// off the set point become adults that learn poorly: the harm shows up
// later. For each homeostasis band, work is split by whether the band's
// signal was out of band when the work started, and later outcomes are
// compared: the failure rate of turns, and the revise-loop rate of
// proposals (a revision was requested). "Runs started while the KV cache
// was over 95% had 3x the revise-loop rate."
//
// A series labelled with an endpoint applies to turns on that endpoint
// (and proposals of their runs); other series apply to all work.

// DamageSide is the work started in or out of band.
type DamageSide struct {
	Turns       int     `json:"turns"`
	FailureRate float64 `json:"failure_rate"` // -1 when no turn
	Proposals   int     `json:"proposals"`
	ReviseRate  float64 `json:"revise_rate"` // -1 when no proposal
}

// DamageRow is one band series' comparison.
type DamageRow struct {
	Band   string     `json:"band"`
	Series string     `json:"series"`
	In     DamageSide `json:"in_band"`
	Out    DamageSide `json:"out_of_band"`
	// FailureRatio and ReviseRatio are out / in; -1 when either side is
	// missing or the in-band rate is 0.
	FailureRatio float64 `json:"failure_ratio"`
	ReviseRatio  float64 `json:"revise_ratio"`
}

// valueAt returns the latest point at or before t no older than stale.
func valueAt(pts []Point, t time.Time, stale time.Duration) (float64, bool) {
	i := sort.Search(len(pts), func(i int) bool { return pts[i].T.After(t) }) - 1
	if i < 0 || t.Sub(pts[i].T) > stale {
		return 0, false
	}
	return pts[i].V, true
}

// work started under a band signal.
type startedWork struct {
	at       time.Time
	endpoint string // "" = any
	failed   *bool  // turns
	revised  *bool  // proposals
}

// CompareDamage splits work by the band at its start. pts must be sorted.
// Pure.
func CompareDamage(b Band, series string, pts []Point, work []startedWork, stale time.Duration) DamageRow {
	ep := ""
	for _, kv := range strings.Split(series, ",") {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "endpoint" {
			ep = v
		}
	}
	row := DamageRow{Band: b.Name, Series: series}
	type acc struct{ turns, fail, props, rev int }
	var in, out acc
	for _, w := range work {
		if ep != "" && w.endpoint != ep {
			continue
		}
		v, ok := valueAt(pts, w.at, stale)
		if !ok {
			continue
		}
		side := &in
		if !b.in(v) {
			side = &out
		}
		if w.failed != nil {
			side.turns++
			if *w.failed {
				side.fail++
			}
		}
		if w.revised != nil {
			side.props++
			if *w.revised {
				side.rev++
			}
		}
	}
	rate := func(n, of int) float64 {
		if of == 0 {
			return -1
		}
		return float64(n) / float64(of)
	}
	row.In = DamageSide{Turns: in.turns, FailureRate: rate(in.fail, in.turns), Proposals: in.props, ReviseRate: rate(in.rev, in.props)}
	row.Out = DamageSide{Turns: out.turns, FailureRate: rate(out.fail, out.turns), Proposals: out.props, ReviseRate: rate(out.rev, out.props)}
	ratio := func(o, i float64) float64 {
		if o < 0 || i <= 0 {
			return -1
		}
		return o / i
	}
	row.FailureRatio = ratio(row.Out.FailureRate, row.In.FailureRate)
	row.ReviseRatio = ratio(row.Out.ReviseRate, row.In.ReviseRate)
	return row
}

// DamageReport is the delayed-damage view.
type DamageReport struct {
	Since time.Time   `json:"since"`
	Now   time.Time   `json:"now"`
	Rows  []DamageRow `json:"rows"`
}

// Damage compares outcomes of work started in and out of each band over
// [now-window, now] (default 7d).
func (s *Service) Damage(ctx context.Context, now time.Time, window time.Duration) (DamageReport, error) {
	c := s.cfg().Homeostasis
	if window <= 0 {
		window = 7 * 24 * time.Hour
	}
	since := now.Add(-window)
	rep := DamageReport{Since: since, Now: now, Rows: []DamageRow{}}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: since, Until: now, Limit: 10000})
	if err != nil {
		return rep, err
	}
	var work []startedWork
	runEP := map[string]string{}
	for _, t := range turns {
		if t.Open || t.Start.IsZero() {
			continue
		}
		succ, ok := turnSuccess(t.Outcome)
		if !ok {
			continue
		}
		failed := succ < 1
		work = append(work, startedWork{at: t.Start, endpoint: t.Endpoint, failed: &failed})
		if t.Endpoint != "" {
			runEP[t.RunID] = t.Endpoint
		}
	}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{Since: since})
	if err != nil {
		return rep, err
	}
	for _, p := range props {
		revised := p.Revises > 0
		work = append(work, startedWork{at: p.CreatedAt, endpoint: runEP[p.RunID], revised: &revised})
	}
	for _, b := range c.Bands {
		series, err := s.bandSeries(ctx, b, since, now, c.Step.Duration)
		if err != nil {
			return rep, err
		}
		bb := b
		stale := c.Stale.Duration
		if b.Signal == SignalPlanBurn {
			if d, err := parsePlanWindow(b.Window); err == nil {
				stale = max(stale, d)
				if b.Max == nil && d > 0 {
					bb.Max = fp(float64(time.Hour) / float64(d))
				}
			}
		}
		if b.Signal == SignalErrorRate || b.Signal == SignalDailySpend {
			stale = c.Step.Duration
		}
		for _, k := range sortedKeys(series) {
			pts := series[k]
			sort.Slice(pts, func(i, j int) bool { return pts[i].T.Before(pts[j].T) })
			row := CompareDamage(bb, k, pts, work, stale)
			if row.In.Turns+row.Out.Turns+row.In.Proposals+row.Out.Proposals > 0 {
				rep.Rows = append(rep.Rows, row)
			}
		}
	}
	return rep, nil
}

func (s *Service) damageSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Damage(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, r := range rep.Rows {
		l := []string{r.Band, r.Series}
		if r.FailureRatio >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_band_damage_failure_ratio", Value: r.FailureRatio, Labels: l})
		}
		if r.ReviseRatio >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_band_damage_revise_ratio", Value: r.ReviseRatio, Labels: l})
		}
	}
	return out, nil
}
