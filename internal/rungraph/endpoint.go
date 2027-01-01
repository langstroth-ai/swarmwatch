package rungraph

import (
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// DeferredMetrics are the scraped gauges that count requests waiting for a
// slot on an inference endpoint (label "endpoint" = scrape target name).
var DeferredMetrics = []string{"llamacpp:requests_deferred", "vllm:num_requests_waiting"}

// LoadSample is one scrape of an endpoint's waiting-request gauge.
type LoadSample struct {
	At       time.Time
	Deferred float64
}

// JoinEndpointQueue infers queue time for turns that report none (PLAN.md
// WS2, acceptance 5): a turn whose first model call hit a local endpoint
// while that endpoint had deferred requests waited for a slot. The scrape
// gauge is treated as a step function (each sample holds until the next,
// the last for maxStep); the queue time is the overlap of the deferred > 0
// steps with the call's wait for its first token (call start → start +
// TTFT, or the turn's end when TTFT is unknown). Evidence is inferred.
//
// samples maps endpoint name to its samples in any order. Turns with an
// explicit queue time are left alone. Pure; returns the number of turns
// that got a queue time.
func JoinEndpointQueue(turns []model.Turn, samples map[string][]LoadSample, maxStep time.Duration) int {
	sorted := make(map[string][]LoadSample, len(samples))
	for ep, ss := range samples {
		cp := append([]LoadSample(nil), ss...)
		sort.Slice(cp, func(i, j int) bool { return cp[i].At.Before(cp[j].At) })
		sorted[ep] = cp
	}
	n := 0
	for i := range turns {
		t := &turns[i]
		if t.Endpoint == "" || t.QueueEvidence == model.EvidenceExplicit {
			continue
		}
		ss := sorted[t.Endpoint]
		if len(ss) == 0 {
			continue
		}
		from := t.Start
		if t.StartMS != nil {
			from = from.Add(time.Duration(*t.StartMS) * time.Millisecond)
		}
		to := t.End
		if t.TTFTMS != nil {
			to = from.Add(time.Duration(*t.TTFTMS) * time.Millisecond)
		}
		if from.IsZero() || !to.After(from) {
			continue
		}
		var overlap time.Duration
		for k, s := range ss {
			if s.Deferred <= 0 {
				continue
			}
			end := s.At.Add(maxStep)
			if k+1 < len(ss) && ss[k+1].At.Before(end) {
				end = ss[k+1].At
			}
			lo, hi := maxTime(s.At, from), minTime(end, to)
			if hi.After(lo) {
				overlap += hi.Sub(lo)
			}
		}
		if overlap > 0 {
			q := overlap.Milliseconds()
			t.QueueMS, t.QueueEvidence = &q, model.EvidenceInferred
			n++
		}
	}
	return n
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
