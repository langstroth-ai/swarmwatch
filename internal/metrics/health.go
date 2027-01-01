package metrics

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// EndpointHealth is one scraped endpoint's state.
type EndpointHealth struct {
	Endpoint string `json:"endpoint"`
	Profile  string `json:"profile"`
	// Up is the latest scrape result: 1 ok, 0 failed, -1 never scraped in
	// the window.
	Up float64 `json:"up"`
	// Llama is set for llama.cpp endpoints with at least one sample in the
	// window; its rates are over the window (scrape.Health).
	Llama *scrape.LlamaHealth `json:"llamacpp,omitempty"`
	At    time.Time           `json:"at"`
}

// ProfileLlama is the llama.cpp scrape profile, the only one with a derived
// health snapshot here; vLLM and Ollama targets report up/down and their
// raw samples.
const ProfileLlama = "llamacpp"

// LlamaSnapshots groups llama.cpp samples into one snapshot per endpoint and
// scrape time, oldest first. "up" samples are skipped.
func LlamaSnapshots(pts []model.MetricPoint) map[string][]scrape.LlamaSnapshot {
	byEP := map[string]map[time.Time][]model.MetricPoint{}
	for _, p := range pts {
		ep := p.Labels["endpoint"]
		if ep == "" || p.Name == "up" {
			continue
		}
		if byEP[ep] == nil {
			byEP[ep] = map[time.Time][]model.MetricPoint{}
		}
		byEP[ep][p.Time] = append(byEP[ep][p.Time], p)
	}
	out := map[string][]scrape.LlamaSnapshot{}
	for ep, byTime := range byEP {
		times := make([]time.Time, 0, len(byTime))
		for t := range byTime {
			times = append(times, t)
		}
		sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
		for _, t := range times {
			out[ep] = append(out[ep], scrape.SnapshotFromPoints(byTime[t], nil))
		}
	}
	return out
}

// InferenceHealth derives per-endpoint health from the raw scrape samples of
// the last window.
func InferenceHealth(ctx context.Context, src store.MetricsStore, now time.Time, window time.Duration) ([]EndpointHealth, error) {
	pts, err := src.MetricPoints(ctx, store.MetricQuery{Since: now.Add(-window)})
	if err != nil {
		return nil, err
	}
	type key struct{ endpoint, profile string }
	eps := map[key]*EndpointHealth{}
	get := func(k key) *EndpointHealth {
		if e, ok := eps[k]; ok {
			return e
		}
		e := &EndpointHealth{Endpoint: k.endpoint, Profile: k.profile, Up: -1}
		eps[k] = e
		return e
	}
	var llamaPts []model.MetricPoint
	for _, p := range pts {
		ep := p.Labels["endpoint"]
		if ep == "" {
			continue
		}
		if p.Name == "up" {
			e := get(key{ep, p.Runtime})
			if !p.Time.Before(e.At) {
				e.Up, e.At = p.Value, p.Time
			}
			continue
		}
		if p.Runtime == ProfileLlama {
			llamaPts = append(llamaPts, p)
		}
	}
	for ep, snaps := range LlamaSnapshots(llamaPts) {
		cur := snaps[len(snaps)-1]
		var h scrape.LlamaHealth
		if len(snaps) > 1 {
			h = scrape.Health(&snaps[0], cur)
		} else {
			h = scrape.Health(nil, cur)
		}
		e := get(key{ep, ProfileLlama})
		e.Llama = &h
		if cur.Time.After(e.At) {
			e.At = cur.Time
		}
	}
	out := make([]EndpointHealth, 0, len(eps))
	for _, e := range eps {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Endpoint != out[j].Endpoint {
			return out[i].Endpoint < out[j].Endpoint
		}
		return out[i].Profile < out[j].Profile
	})
	return out, nil
}
