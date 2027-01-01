package cost

import (
	"errors"
	"sort"
	"time"
)

// PowerSample is an instantaneous power reading for a host, in watts.
type PowerSample struct {
	Time  time.Time
	Watts float64
}

// EnergyModel converts component power into wall energy (DESIGN.md §8.3):
//
//	P_host = (Σ GPU + CPU package power + BaseWatts) / PSUEfficiency
//
// A wall meter reading, when present, is used as-is (PSUEfficiency 1, no
// base overhead).
type EnergyModel struct {
	BaseWatts     float64
	PSUEfficiency float64 // 0 < e <= 1; 0 means 1
	// MaxGap, when > 0, stops integration across sample gaps longer than
	// it (host off, exporter down): such a gap contributes no energy rather
	// than a straight line between distant readings.
	MaxGap time.Duration
}

// WallWatts applies the model to a component power reading.
func (m EnergyModel) WallWatts(componentWatts float64) float64 {
	e := m.PSUEfficiency
	if e <= 0 || e > 1 {
		e = 1
	}
	return (componentWatts + m.BaseWatts) / e
}

// KWh integrates component power samples (trapezoidal) through the model.
func (m EnergyModel) KWh(samples []PowerSample) float64 {
	s := append([]PowerSample(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i].Time.Before(s[j].Time) })
	var wh float64
	for i := 1; i < len(s); i++ {
		if m.gap(s[i-1].Time, s[i].Time) {
			continue
		}
		dt := s[i].Time.Sub(s[i-1].Time).Hours()
		wh += dt * (m.WallWatts(s[i-1].Watts) + m.WallWatts(s[i].Watts)) / 2
	}
	return wh / 1000
}

func (m EnergyModel) gap(a, b time.Time) bool { return m.MaxGap > 0 && b.Sub(a) > m.MaxGap }

// Tariff returns the price of one kWh at a time. FlatTariff is the simplest;
// time-of-use and seasonal tariffs implement the same signature.
type Tariff func(at time.Time) float64

// FlatTariff is a constant $/kWh.
func FlatTariff(usdPerKWh float64) Tariff { return func(time.Time) float64 { return usdPerKWh } }

// EnergyCostUSD integrates power × tariff over the samples.
func (m EnergyModel) EnergyCostUSD(samples []PowerSample, tariff Tariff) float64 {
	s := append([]PowerSample(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i].Time.Before(s[j].Time) })
	var usd float64
	for i := 1; i < len(s); i++ {
		if m.gap(s[i-1].Time, s[i].Time) {
			continue
		}
		kwh := s[i].Time.Sub(s[i-1].Time).Hours() * (m.WallWatts(s[i-1].Watts) + m.WallWatts(s[i].Watts)) / 2 / 1000
		usd += kwh * tariff(s[i-1].Time)
	}
	return usd
}

// Work is one request's share of an interval on one GPU or endpoint.
type Work struct {
	SubjectID       string
	PromptUncached  int64
	GeneratedTokens int64
	// Start and End bound the request in time; Attribute spreads its
	// weight uniformly over [Start, End]. Split ignores them.
	Start, End time.Time
}

// WeightsFromThroughput derives α/β from measured prefill and decode
// throughput (tokens/s) on an endpoint: a token's share of GPU time is
// inversely proportional to its throughput, so with β = 1,
// α = decode_tps / prefill_tps. Non-positive inputs give the 1:1 default.
func WeightsFromThroughput(prefillTPS, decodeTPS float64) SplitWeights {
	if prefillTPS <= 0 || decodeTPS <= 0 {
		return SplitWeights{1, 1}
	}
	return SplitWeights{Alpha: decodeTPS / prefillTPS, Beta: 1}
}

// SplitWeights are α (prefill) and β (decode) in w = α·prompt + β·generated.
// Defaults come from measured prefill vs decode throughput per endpoint;
// with no measurement, α=β=1.
type SplitWeights struct{ Alpha, Beta float64 }

// ErrNoWork is returned when there is nothing to attribute energy to.
var ErrNoWork = errors.New("no work in interval")

// Split attributes busyUSD across work items by weight. Idle cost is not
// passed here: it stays in the host's idle bucket (the maintainer-approved
// default), and spreading it is a separate, optional step.
func Split(busyUSD float64, work []Work, w SplitWeights) (map[string]float64, error) {
	w = w.orDefault()
	var total float64
	weights := make([]float64, len(work))
	for i, x := range work {
		weights[i] = w.weight(x)
		total += weights[i]
	}
	if total <= 0 {
		return nil, ErrNoWork
	}
	out := make(map[string]float64, len(work))
	for i, x := range work {
		out[x.SubjectID] += busyUSD * weights[i] / total
	}
	return out, nil
}

func (w SplitWeights) orDefault() SplitWeights {
	if w.Alpha == 0 && w.Beta == 0 {
		return SplitWeights{1, 1}
	}
	return w
}

func (w SplitWeights) weight(x Work) float64 {
	return w.Alpha*float64(x.PromptUncached) + w.Beta*float64(x.GeneratedTokens)
}

// Share is an amount of energy and its cost.
type Share struct {
	KWh float64 `json:"kwh"`
	USD float64 `json:"usd"`
}

func (s *Share) add(kwh, usd float64) { s.KWh += kwh; s.USD += usd }

// Attribution is one host's energy over a window, split into per-request
// busy shares and the idle bucket (DESIGN.md §8.3). Total = Σ Busy + Idle
// (+ the spread amounts when SpreadIdle was used, which are already inside
// Busy; Idle then still reports how much was spread).
type Attribution struct {
	Total      Share            `json:"total"`
	Busy       map[string]Share `json:"busy"`
	Idle       Share            `json:"idle"`
	IdleSpread bool             `json:"idle_spread,omitempty"`
}

// AttributeOptions tune Attribute.
type AttributeOptions struct {
	Weights SplitWeights
	// SpreadIdle distributes idle energy over the window's requests in
	// proportion to their busy cost (OpenCost-style). Off by default: the
	// maintainer-approved default keeps idle in its own bucket.
	SpreadIdle bool
}

// Attribute integrates power samples (trapezoidal, through the model,
// priced at the tariff at each segment's start) and attributes each
// segment's energy to the requests active in it, weighted by
// w = α·prompt + β·generated pro-rated by how much of each request falls in
// the segment. Segments with no active request go to the idle bucket. A
// request with End <= Start counts as an instant at Start.
func (m EnergyModel) Attribute(samples []PowerSample, tariff Tariff, work []Work, opt AttributeOptions) Attribution {
	w := opt.Weights.orDefault()
	s := append([]PowerSample(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i].Time.Before(s[j].Time) })
	out := Attribution{Busy: map[string]Share{}}
	weights := make([]float64, len(work))
	for i, x := range work {
		weights[i] = w.weight(x)
	}
	segW := make([]float64, len(work))
	for i := 1; i < len(s); i++ {
		a, b := s[i-1].Time, s[i].Time
		if m.gap(a, b) || !b.After(a) {
			continue
		}
		kwh := b.Sub(a).Hours() * (m.WallWatts(s[i-1].Watts) + m.WallWatts(s[i].Watts)) / 2 / 1000
		usd := kwh * tariff(a)
		out.Total.add(kwh, usd)
		var total float64
		for j, x := range work {
			segW[j] = weights[j] * overlapFrac(x.Start, x.End, a, b)
			total += segW[j]
		}
		if total <= 0 {
			out.Idle.add(kwh, usd)
			continue
		}
		for j, x := range work {
			if segW[j] == 0 {
				continue
			}
			f := segW[j] / total
			sh := out.Busy[x.SubjectID]
			sh.add(kwh*f, usd*f)
			out.Busy[x.SubjectID] = sh
		}
	}
	if opt.SpreadIdle && out.Idle.KWh > 0 && len(out.Busy) > 0 {
		var busyUSD, busyKWh float64
		for _, sh := range out.Busy {
			busyUSD += sh.USD
			busyKWh += sh.KWh
		}
		for id, sh := range out.Busy {
			f := sh.KWh / busyKWh
			if busyUSD > 0 {
				f = sh.USD / busyUSD
			}
			sh.add(out.Idle.KWh*f, out.Idle.USD*f)
			out.Busy[id] = sh
		}
		out.IdleSpread = true
	}
	return out
}

// overlapFrac is the fraction of request [rs, re] inside segment [a, b).
func overlapFrac(rs, re, a, b time.Time) float64 {
	if !re.After(rs) { // instantaneous
		if !rs.Before(a) && rs.Before(b) {
			return 1
		}
		return 0
	}
	lo, hi := rs, re
	if a.After(lo) {
		lo = a
	}
	if b.Before(hi) {
		hi = b
	}
	if !hi.After(lo) {
		return 0
	}
	return float64(hi.Sub(lo)) / float64(re.Sub(rs))
}

// SumSeries adds component power series (one per GPU, CPU package, …)
// into one: at every timestamp of any series, each series contributes its
// latest value (step hold). Output starts once every series has a sample,
// so a late-starting exporter doesn't read as a power drop.
func SumSeries(series ...[]PowerSample) []PowerSample {
	var live [][]PowerSample
	for _, s := range series {
		if len(s) == 0 {
			continue
		}
		c := append([]PowerSample(nil), s...)
		sort.Slice(c, func(i, j int) bool { return c[i].Time.Before(c[j].Time) })
		live = append(live, c)
	}
	if len(live) == 0 {
		return nil
	}
	if len(live) == 1 {
		return live[0]
	}
	var start time.Time
	var times []time.Time
	for _, s := range live {
		if s[0].Time.After(start) {
			start = s[0].Time
		}
		for _, p := range s {
			times = append(times, p.Time)
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	idx := make([]int, len(live))
	var out []PowerSample
	for i, t := range times {
		if t.Before(start) || (i > 0 && t.Equal(times[i-1])) {
			continue
		}
		var sum float64
		for k, s := range live {
			for idx[k]+1 < len(s) && !s[idx[k]+1].Time.After(t) {
				idx[k]++
			}
			sum += s[idx[k]].Watts
		}
		out = append(out, PowerSample{Time: t, Watts: sum})
	}
	return out
}

// Clip returns the samples inside [a, b], adding linearly interpolated
// samples at a and b when readings straddle them (and, with maxGap > 0,
// are no further apart than maxGap), so adjacent windows integrate to the
// same total as one long window.
func Clip(samples []PowerSample, a, b time.Time, maxGap time.Duration) []PowerSample {
	s := append([]PowerSample(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i].Time.Before(s[j].Time) })
	interp := func(t time.Time) (PowerSample, bool) {
		for i := 1; i < len(s); i++ {
			p, q := s[i-1], s[i]
			if p.Time.Before(t) && q.Time.After(t) {
				if maxGap > 0 && q.Time.Sub(p.Time) > maxGap {
					return PowerSample{}, false
				}
				f := float64(t.Sub(p.Time)) / float64(q.Time.Sub(p.Time))
				return PowerSample{Time: t, Watts: p.Watts + f*(q.Watts-p.Watts)}, true
			}
		}
		return PowerSample{}, false
	}
	var out []PowerSample
	if p, ok := interp(a); ok {
		out = append(out, p)
	}
	for _, p := range s {
		if !p.Time.Before(a) && !p.Time.After(b) {
			out = append(out, p)
		}
	}
	if p, ok := interp(b); ok {
		out = append(out, p)
	}
	return out
}
