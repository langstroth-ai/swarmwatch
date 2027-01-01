// Package calibrate scores agents' stated confidence against measured
// outcomes (PLAN.md WS7): Brier score with its reliability / resolution /
// uncertainty decomposition, binned reliability curves with Wilson
// intervals, bootstrap intervals for the Brier score, per agent × model ×
// task-type cells with a minimum sample size and fallback, rolling windows,
// and effort estimates scored as log-ratios. Everything here is pure: no
// store, no clock.
//
// Self-reports stay out of control signals until a cell is calibrated
// (docs/brand/bee-inspired-design.md §2 amendment); swarmwatch publishes the
// scores and never routes on them.
package calibrate

import (
	"math"
	"math/rand/v2"
	"sort"
	"time"
)

// Sources keep live and offline (benchmark) series apart; they are never
// mixed silently.
const (
	SourceLive    = "live"
	SourceOffline = "offline"
)

// Prediction is one stated confidence and what happened.
type Prediction struct {
	Agent      string
	Model      string
	TaskType   string
	Source     string // live | offline
	Confidence float64
	Success    bool
	Time       time.Time
}

// Bin is one reliability-curve bucket.
type Bin struct {
	Lo       float64 `json:"lo"`
	Hi       float64 `json:"hi"`
	N        int     `json:"n"`
	MeanConf float64 `json:"mean_confidence"`
	Observed float64 `json:"observed_rate"`
	CILo     float64 `json:"ci_lo"` // Wilson 95% interval of the observed rate
	CIHi     float64 `json:"ci_hi"`
}

// Result is a calibration result.
type Result struct {
	N           int     `json:"n"`
	Brier       float64 `json:"brier"`
	BrierCILo   float64 `json:"brier_ci_lo"` // bootstrap 95%
	BrierCIHi   float64 `json:"brier_ci_hi"`
	Reliability float64 `json:"reliability"` // lower is better
	Resolution  float64 `json:"resolution"`  // higher is better
	Uncertainty float64 `json:"uncertainty"`
	BaseRate    float64 `json:"base_rate"`
	MeanConf    float64 `json:"mean_confidence"`
	Curve       []Bin   `json:"curve"`
}

// Options tune Score.
type Options struct {
	Bins      int    // equal-width bins over [0,1] (default 10)
	Bootstrap int    // resamples for the Brier interval (default 1000; <0 disables)
	Seed      uint64 // bootstrap seed (deterministic results)
}

func (o Options) withDefaults() Options {
	if o.Bins <= 0 {
		o.Bins = 10
	}
	if o.Bootstrap == 0 {
		o.Bootstrap = 1000
	}
	return o
}

func clamp01(x float64) float64 { return math.Max(0, math.Min(1, x)) }

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// BinIndex returns the bin a confidence falls in; 1.0 goes in the last bin.
func BinIndex(conf float64, bins int) int {
	i := int(clamp01(conf) * float64(bins))
	if i >= bins {
		i = bins - 1
	}
	return i
}

// Score computes the Brier score, its Murphy decomposition over the bins
// (Brier = reliability − resolution + uncertainty; exact when forecasts in
// a bin are equal, otherwise up to the within-bin variance), the
// reliability curve and intervals. Empty input gives N = 0.
func Score(ps []Prediction, opt Options) Result {
	opt = opt.withDefaults()
	s := Result{N: len(ps)}
	if len(ps) == 0 {
		return s
	}
	type acc struct {
		n          int
		conf, succ float64
	}
	bins := make([]acc, opt.Bins)
	var sq, succ, conf float64
	for _, p := range ps {
		c, y := clamp01(p.Confidence), b2f(p.Success)
		sq += (c - y) * (c - y)
		succ += y
		conf += c
		b := &bins[BinIndex(c, opt.Bins)]
		b.n++
		b.conf += c
		b.succ += y
	}
	n := float64(len(ps))
	s.Brier, s.BaseRate, s.MeanConf = sq/n, succ/n, conf/n
	s.Uncertainty = s.BaseRate * (1 - s.BaseRate)
	for i, b := range bins {
		if b.n == 0 {
			continue
		}
		fk, ok := b.conf/float64(b.n), b.succ/float64(b.n)
		w := float64(b.n) / n
		s.Reliability += w * (fk - ok) * (fk - ok)
		s.Resolution += w * (ok - s.BaseRate) * (ok - s.BaseRate)
		lo, hi := Wilson(int(b.succ), b.n, 1.959964)
		s.Curve = append(s.Curve, Bin{
			Lo: float64(i) / float64(opt.Bins), Hi: float64(i+1) / float64(opt.Bins), N: b.n,
			MeanConf: fk, Observed: ok, CILo: lo, CIHi: hi,
		})
	}
	s.BrierCILo, s.BrierCIHi = s.Brier, s.Brier
	if opt.Bootstrap > 0 && len(ps) > 1 {
		r := rand.New(rand.NewPCG(opt.Seed, 0x5ca1ab1e))
		sqs := make([]float64, len(ps))
		for i, p := range ps {
			c, y := clamp01(p.Confidence), b2f(p.Success)
			sqs[i] = (c - y) * (c - y)
		}
		means := make([]float64, opt.Bootstrap)
		for k := range means {
			t := 0.0
			for range sqs {
				t += sqs[r.IntN(len(sqs))]
			}
			means[k] = t / n
		}
		sort.Float64s(means)
		s.BrierCILo = means[int(0.025*float64(len(means)))]
		s.BrierCIHi = means[min(len(means)-1, int(0.975*float64(len(means))))]
	}
	return s
}

// Wilson returns the Wilson score interval for k successes in n trials.
func Wilson(k, n int, z float64) (lo, hi float64) {
	if n == 0 {
		return 0, 1
	}
	nf := float64(n)
	p := float64(k) / nf
	den := 1 + z*z/nf
	center := (p + z*z/(2*nf)) / den
	half := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / den
	return clamp01(center - half), clamp01(center + half)
}

// Window filters predictions to those at or after now - d (d <= 0 keeps
// everything: the "all" window).
func Window(ps []Prediction, now time.Time, d time.Duration) []Prediction {
	if d <= 0 {
		return ps
	}
	cut := now.Add(-d)
	var out []Prediction
	for _, p := range ps {
		if !p.Time.Before(cut) {
			out = append(out, p)
		}
	}
	return out
}

// Windows are the standard rolling windows (0 = all time).
var Windows = map[string]time.Duration{"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "all": 0}
