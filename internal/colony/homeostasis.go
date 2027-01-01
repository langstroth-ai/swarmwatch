package colony

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Homeostasis bands (bee-inspired-design §13). A colony holds the brood
// nest within a degree; small excursions do delayed damage, so measure the
// band, not just the failures. Each band names a signal and its bounds;
// the view samples the signal on a grid over the window and reports time
// in band, the current value and how long the current excursion has
// lasted. "92% of the day in band" says more than a spike chart.
//
// Signals:
//
//	plan_burn    a plan window's burn rate, used ratio per hour (Window: "5h", "7d"); default max = 1/window, the rate that runs out exactly at reset; a rate stays current for one window
//	daily_spend  ledger spend since local midnight, USD
//	error_rate   share of turns ending in error, per Step bucket
//	metric       a raw metric (scraped or OTLP), latest sample per label set; Match filters labels

// Band signals.
const (
	SignalPlanBurn   = "plan_burn"
	SignalDailySpend = "daily_spend"
	SignalErrorRate  = "error_rate"
	SignalMetric     = "metric"
)

// Band is one homeostasis band.
type Band struct {
	Name   string            `json:"name"`
	Signal string            `json:"signal"`
	Window string            `json:"window,omitempty"` // plan_burn: plan window ("5h")
	Metric string            `json:"metric,omitempty"` // metric
	Match  map[string]string `json:"match,omitempty"`  // metric label filter
	// Min and Max bound the band; nil = unbounded on that side.
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
}

func (b Band) in(v float64) bool {
	return (b.Min == nil || v >= *b.Min) && (b.Max == nil || v <= *b.Max)
}

func fp(v float64) *float64 { return &v }

// DefaultBands are conservative starting points; a colony config replaces
// them.
func DefaultBands() []Band {
	return []Band{
		{Name: "plan-burn-5h", Signal: SignalPlanBurn, Window: "5h"},
		{Name: "plan-burn-7d", Signal: SignalPlanBurn, Window: "7d"},
		{Name: "daily-spend", Signal: SignalDailySpend, Max: fp(25)},
		{Name: "turn-error-rate", Signal: SignalErrorRate, Max: fp(0.1)},
		{Name: "kv-cache", Signal: SignalMetric, Metric: "vllm:kv_cache_usage_perc", Max: fp(0.9)},
		{Name: "llama-context-pressure", Signal: SignalMetric, Metric: "llamacpp:context_pressure", Max: fp(0.9)},
		{Name: "queue-depth", Signal: SignalMetric, Metric: "llamacpp:requests_deferred", Max: fp(4)},
	}
}

// Point is one sample of a signal series.
type Point struct {
	T time.Time
	V float64
}

// BandSeries is one band over one series (a label set, a plan account).
type BandSeries struct {
	Band    string   `json:"band"`
	Series  string   `json:"series"` // label set or account; "" for colony-wide signals
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
	Known   int      `json:"known_samples"` // grid points with a value
	InBand  float64  `json:"time_in_band"`  // share of known grid points in band; -1 when none known
	Current float64  `json:"current"`
	Status  string   `json:"status"` // in | above | below | unknown
	// ExcursionMS is how long the signal has been continuously out of band
	// up to now (0 when in band).
	ExcursionMS int64 `json:"excursion_ms"`
	Excursions  int   `json:"excursions"` // separate out-of-band stretches in the window
}

// EvaluateBand samples pts (sorted or not) on a grid of step over
// [since, now]: the value at a grid point is the latest point at or before
// it, no older than stale. Pure.
func EvaluateBand(b Band, series string, pts []Point, since, now time.Time, step, stale time.Duration) BandSeries {
	sort.Slice(pts, func(i, j int) bool { return pts[i].T.Before(pts[j].T) })
	bs := BandSeries{Band: b.Name, Series: series, Min: b.Min, Max: b.Max, InBand: -1, Status: "unknown"}
	in, j := 0, -1
	var outSince time.Time // first grid point of the current excursion
	for t := since; !t.After(now); t = t.Add(step) {
		for j+1 < len(pts) && !pts[j+1].T.After(t) {
			j++
		}
		if j < 0 || t.Sub(pts[j].T) > stale {
			bs.Status, outSince = "unknown", time.Time{}
			continue
		}
		v := pts[j].V
		bs.Known++
		bs.Current = v
		switch {
		case b.in(v):
			in++
			bs.Status, outSince = "in", time.Time{}
			continue
		case b.Min != nil && v < *b.Min:
			bs.Status = "below"
		default:
			bs.Status = "above"
		}
		if outSince.IsZero() {
			outSince = t
			bs.Excursions++
		}
	}
	if bs.Known > 0 {
		bs.InBand = float64(in) / float64(bs.Known)
	}
	if !outSince.IsZero() {
		bs.ExcursionMS = now.Sub(outSince).Milliseconds()
	}
	return bs
}

// HomeostasisReport is the bands view.
type HomeostasisReport struct {
	Since  time.Time    `json:"since"`
	Now    time.Time    `json:"now"`
	Step   string       `json:"step"`
	Series []BandSeries `json:"series"`
}

// Homeostasis evaluates every configured band over [now-window, now].
func (s *Service) Homeostasis(ctx context.Context, now time.Time, window time.Duration) (HomeostasisReport, error) {
	c := s.cfg().Homeostasis
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	step, stale := c.Step.Duration, c.Stale.Duration
	rep := HomeostasisReport{Since: since, Now: now, Step: step.String(), Series: []BandSeries{}}
	for _, b := range c.Bands {
		series, err := s.bandSeries(ctx, b, since, now, step)
		if err != nil {
			return rep, fmt.Errorf("band %s: %w", b.Name, err)
		}
		bb := b
		if b.Signal == SignalPlanBurn && b.Max == nil {
			if d, err := parsePlanWindow(b.Window); err == nil && d > 0 {
				bb.Max = fp(float64(time.Hour) / float64(d))
			}
		}
		st := stale
		switch b.Signal {
		case SignalErrorRate, SignalDailySpend:
			st = step // bucketed signals are always current
		case SignalPlanBurn:
			// Plan samples are sparse: a measured burn rate stays the best
			// estimate for the length of its window.
			if d, err := parsePlanWindow(b.Window); err == nil {
				st = max(st, d)
			}
		}
		for _, k := range sortedKeys(series) {
			rep.Series = append(rep.Series, EvaluateBand(bb, k, series[k], since, now, step, max(st, step)))
		}
	}
	return rep, nil
}

// parsePlanWindow reads "5h", "7d".
func parsePlanWindow(w string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(w, "d"); ok {
		d, err := time.ParseDuration(n + "h")
		return d * 24, err
	}
	return time.ParseDuration(w)
}

func (s *Service) bandSeries(ctx context.Context, b Band, since, now time.Time, step time.Duration) (map[string][]Point, error) {
	out := map[string][]Point{}
	switch b.Signal {
	case SignalPlanBurn:
		ps, err := s.Store.PlanSamples(ctx, since.Add(-6*time.Hour), now.Add(time.Nanosecond))
		if err != nil {
			return nil, err
		}
		by := map[string][]store.PlanSample{}
		for _, p := range ps {
			if p.Window == b.Window {
				k := firstNonEmpty(p.AccountID, p.Source)
				by[k] = append(by[k], p)
			}
		}
		for k, ss := range by {
			sort.Slice(ss, func(i, j int) bool { return ss[i].Time.Before(ss[j].Time) })
			for i := 1; i < len(ss); i++ {
				dt := ss[i].Time.Sub(ss[i-1].Time).Hours()
				du := ss[i].UsedRatio - ss[i-1].UsedRatio
				if dt <= 0 || du < 0 { // a reset
					continue
				}
				out[k] = append(out[k], Point{ss[i].Time, du / dt})
			}
		}
	case SignalDailySpend:
		rows, err := s.Store.EffectiveLedger(ctx, store.LedgerFilter{From: metrics.Midnight(since, s.cfg().location()), To: now})
		if err != nil {
			return nil, err
		}
		for t := since; !t.After(now); t = t.Add(step) {
			mid := metrics.Midnight(t, s.cfg().location())
			sum := 0.0
			for _, r := range rows {
				if !r.Start.Before(mid) && !r.Start.After(t) {
					sum += r.AmountUSD
				}
			}
			out[""] = append(out[""], Point{t, sum})
		}
	case SignalErrorRate:
		turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: since.Add(-step), Until: now, Limit: 10000})
		if err != nil {
			return nil, err
		}
		for t := since; !t.After(now); t = t.Add(step) {
			n, e := 0, 0
			for _, tr := range turns {
				if tr.Open || tr.Outcome == model.OutcomeUnknown || tr.Start.Before(t.Add(-step)) || tr.Start.After(t) {
					continue
				}
				n++
				if tr.Outcome == model.OutcomeError {
					e++
				}
			}
			if n > 0 {
				out[""] = append(out[""], Point{t, float64(e) / float64(n)})
			}
		}
	case SignalMetric:
		pts, err := s.Store.MetricPoints(ctx, store.MetricQuery{Name: b.Metric, Since: since.Add(-s.cfg().Homeostasis.Stale.Duration)})
		if err != nil {
			return nil, err
		}
		for _, p := range pts {
			ok := true
			for k, v := range b.Match {
				ok = ok && p.Labels[k] == v
			}
			if ok && !p.Time.After(now) {
				k := labelString(p.Labels)
				out[k] = append(out[k], Point{p.Time, p.Value})
			}
		}
	default:
		return nil, fmt.Errorf("unknown signal %q", b.Signal)
	}
	return out, nil
}

func labelString(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}

// Homeostasis checks (alert.ColonyParams.Check).
const (
	CheckExcursion  = "excursion"
	CheckTimeInBand = "time_in_band"
)

func (s *Service) observeHomeostasis(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.Homeostasis(ctx, now, r.Window.Duration)
	if err != nil {
		return nil, err
	}
	var out []alert.Observation
	for _, bs := range rep.Series {
		if r.Band != "" && bs.Band != r.Band || bs.Known == 0 {
			continue
		}
		l := map[string]string{"band": bs.Band, "series": bs.Series}
		switch r.Check {
		case CheckTimeInBand:
			out = append(out, alert.Observation{Labels: l, Value: bs.InBand, Active: bs.InBand < r.Threshold,
				Summary: fmt.Sprintf("%s%s: %.0f%% of the last %s in band (want %.0f%%)", bs.Band, seriesSuffix(bs.Series),
					100*bs.InBand, r.Window.Duration, 100*r.Threshold)})
		default: // excursion: sustained out of band; the rule's "for" sets how long
			out = append(out, alert.Observation{Labels: l, Value: bs.Current, Active: bs.Status == "above" || bs.Status == "below",
				Summary: fmt.Sprintf("%s%s %s its band at %.3g for %s (%.0f%% of the last %s in band)", bs.Band, seriesSuffix(bs.Series),
					bs.Status, bs.Current, time.Duration(bs.ExcursionMS)*time.Millisecond, 100*bs.InBand, r.Window.Duration)})
		}
	}
	return out, nil
}

func seriesSuffix(s string) string {
	if s == "" {
		return ""
	}
	return " {" + s + "}"
}

func (s *Service) homeostasisSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Homeostasis(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, bs := range rep.Series {
		if bs.Known == 0 {
			continue
		}
		l := []string{bs.Band, bs.Series}
		out = append(out,
			metrics.Sample{Name: "swarmwatch_band_time_in_band_ratio", Value: bs.InBand, Labels: l},
			metrics.Sample{Name: "swarmwatch_band_excursion_seconds", Value: float64(bs.ExcursionMS) / 1000, Labels: l})
	}
	return out, nil
}
