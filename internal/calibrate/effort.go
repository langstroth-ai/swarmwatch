package calibrate

import "math"

// Estimate is an agent's stated effort and what it took.
type Estimate struct {
	Agent, Model, TaskType string
	EstimatedSeconds       float64
	ActualSeconds          float64
}

// EffortScore summarises estimates as log-ratios ln(estimated / actual):
// Bias > 0 means the agent overestimates, < 0 underestimates; MeanAbs is
// the typical error (ln 2 ≈ 0.69 is "off by a factor of two"). Estimates
// with a non-positive side are skipped.
type EffortScore struct {
	N       int     `json:"n"`
	Bias    float64 `json:"mean_log_ratio"`
	MeanAbs float64 `json:"mean_abs_log_ratio"`
	// Factor is exp(MeanAbs): the typical multiplicative error.
	Factor float64 `json:"typical_factor"`
}

// ScoreEffort scores estimates.
func ScoreEffort(es []Estimate) EffortScore {
	var s EffortScore
	var sum, abs float64
	for _, e := range es {
		if e.EstimatedSeconds <= 0 || e.ActualSeconds <= 0 {
			continue
		}
		r := math.Log(e.EstimatedSeconds / e.ActualSeconds)
		sum += r
		abs += math.Abs(r)
		s.N++
	}
	if s.N > 0 {
		s.Bias, s.MeanAbs = sum/float64(s.N), abs/float64(s.N)
		s.Factor = math.Exp(s.MeanAbs)
	}
	return s
}
