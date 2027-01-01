package api

// Inference health and hosts (DESIGN.md §9, PLAN.md WS4):
//
//	GET /api/v1/inference?window=1h&at=   per endpoint: health over the window,
//	                                      a load series and the turn-latency overlay
//	GET /api/v1/hosts?at=                 hosts (ui_hosts.go)
//
// Read-only; computed from scraped metric points, turns and host heartbeats.

import (
	"context"
	"net/http"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// EndpointSample is one scrape's load reading. Fields a profile lacks are
// -1.
type EndpointSample struct {
	At         time.Time `json:"at"`
	Running    float64   `json:"running"`     // requests being processed
	Waiting    float64   `json:"waiting"`     // requests deferred / queued
	SlotsBusy  float64   `json:"slots_busy"`  // llama.cpp
	SlotsTotal float64   `json:"slots_total"` // llama.cpp
	// Pressure is KV-cache usage (vLLM) or context pressure (llama.cpp), 0..1.
	Pressure float64 `json:"pressure"`
}

// TurnPoint is one turn served by an endpoint, for the latency overlay.
type TurnPoint struct {
	TurnID     string    `json:"turn_id"`
	RunID      string    `json:"run_id"`
	Agent      string    `json:"agent"`
	Start      time.Time `json:"start"`
	DurationMS *int64    `json:"duration_ms,omitempty"`
	QueueMS    *int64    `json:"queue_ms,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
}

// EndpointView is one inference endpoint.
type EndpointView struct {
	Endpoint string `json:"endpoint"`
	Profile  string `json:"profile"`
	// Up is the latest scrape result: 1 ok, 0 failed, -1 not scraped in the
	// window.
	Up     float64             `json:"up"`
	At     time.Time           `json:"at,omitzero"`
	Llama  *scrape.LlamaHealth `json:"llamacpp,omitempty"`
	VLLM   *scrape.VLLMHealth  `json:"vllm,omitempty"`
	Series []EndpointSample    `json:"series"`
	// Latest is the newest sample (zero when none).
	Latest   EndpointSample `json:"latest"`
	Turns    []TurnPoint    `json:"turns"`
	Queue    Quantiles      `json:"turn_queue_ms"`
	Duration Quantiles      `json:"turn_duration_ms"`
	// Calls are the requests a gateway or proxy reported for this endpoint
	// (ui_calls.go); nil when none did.
	Calls *CallStats `json:"calls,omitempty"`
}

// InferenceView is the /inference response.
type InferenceView struct {
	At        time.Time      `json:"at"`
	From      time.Time      `json:"from"`
	Endpoints []EndpointView `json:"endpoints"`
}

// BuildEndpoints groups metric points by endpoint and profile and derives
// health, load series and the turn overlay. Pure.
func BuildEndpoints(pts []model.MetricPoint, turns []model.Turn) []EndpointView {
	type key struct{ ep, profile string }
	type acc struct {
		v      *EndpointView
		byTime map[time.Time][]model.MetricPoint
	}
	eps := map[key]*acc{}
	byEP := map[string][]*acc{}
	get := func(k key) *acc {
		if a, ok := eps[k]; ok {
			return a
		}
		a := &acc{v: &EndpointView{Endpoint: k.ep, Profile: k.profile, Up: -1}, byTime: map[time.Time][]model.MetricPoint{}}
		eps[k] = a
		byEP[k.ep] = append(byEP[k.ep], a)
		return a
	}
	for _, p := range pts {
		ep := p.Labels["endpoint"]
		if ep == "" {
			continue
		}
		a := get(key{ep, p.Runtime})
		if p.Name == "up" {
			if !p.Time.Before(a.v.At) {
				a.v.Up, a.v.At = p.Value, p.Time
			}
			continue
		}
		a.byTime[p.Time] = append(a.byTime[p.Time], p)
	}
	for _, a := range eps {
		times := make([]time.Time, 0, len(a.byTime))
		for t := range a.byTime {
			times = append(times, t)
		}
		sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
		a.v.Series = []EndpointSample{}
		switch a.v.Profile {
		case "llamacpp":
			var snaps []scrape.LlamaSnapshot
			for _, t := range times {
				s := scrape.SnapshotFromPoints(a.byTime[t], nil)
				s.Time = t
				snaps = append(snaps, s)
				m := s.Metrics
				g := func(n string) float64 {
					if v, ok := m[n]; ok {
						return v
					}
					return -1
				}
				a.v.Series = append(a.v.Series, EndpointSample{At: t, Running: g("llamacpp:requests_processing"),
					Waiting: g("llamacpp:requests_deferred"), SlotsBusy: g(scrape.LlamaSlotsBusy), SlotsTotal: g(scrape.LlamaSlotsTotal),
					Pressure: g(scrape.LlamaContextPressure)})
			}
			if n := len(snaps); n > 0 {
				var h scrape.LlamaHealth
				if n > 1 {
					h = scrape.Health(&snaps[0], snaps[n-1])
				} else {
					h = scrape.Health(nil, snaps[0])
				}
				// /metrics carries no slot list; the /slots poller's gauges do.
				last := snaps[n-1].Metrics
				if v, ok := last[scrape.LlamaSlotsTotal]; ok {
					h.TotalSlots = int(v)
				}
				if v, ok := last[scrape.LlamaSlotsBusy]; ok {
					h.BusySlots = int(v)
				}
				if v, ok := last[scrape.LlamaContextPressure]; ok {
					h.ContextPressure = v
				}
				a.v.Llama = &h
			}
		case "vllm":
			var snaps []scrape.Snapshot
			for _, t := range times {
				s := scrape.SummedSnapshot(a.byTime[t])
				s.Time = t
				snaps = append(snaps, s)
				g := func(n string) float64 {
					if v, ok := s.Metrics[n]; ok {
						return v
					}
					return -1
				}
				kv := -1.0
				for _, n := range []string{"vllm:kv_cache_usage_perc", "vllm:gpu_cache_usage_perc"} {
					if v, ok := s.Max[n]; ok {
						kv = v
						break
					}
				}
				a.v.Series = append(a.v.Series, EndpointSample{At: t, Running: g("vllm:num_requests_running"),
					Waiting: g("vllm:num_requests_waiting"), SlotsBusy: -1, SlotsTotal: -1, Pressure: kv})
			}
			if n := len(snaps); n > 0 {
				var h scrape.VLLMHealth
				if n > 1 {
					h = scrape.VLLMHealthFrom(&snaps[0], snaps[n-1])
				} else {
					h = scrape.VLLMHealthFrom(nil, snaps[0])
				}
				a.v.VLLM = &h
			}
		default:
			for _, t := range times {
				a.v.Series = append(a.v.Series, EndpointSample{At: t, Running: -1, Waiting: -1, SlotsBusy: -1, SlotsTotal: -1, Pressure: -1})
			}
		}
		if n := len(a.v.Series); n > 0 {
			a.v.Latest = a.v.Series[n-1]
			if a.v.Latest.At.After(a.v.At) && a.v.Up < 0 {
				a.v.At = a.v.Latest.At
			}
		}
	}
	// Turn overlay: a turn names its endpoint; attach it to every profile
	// scraped at that endpoint (usually one).
	for _, t := range turns {
		if t.Endpoint == "" {
			continue
		}
		as := byEP[t.Endpoint]
		if len(as) == 0 {
			as = []*acc{get(key{t.Endpoint, "unscraped"})}
			as[0].v.Series = []EndpointSample{}
		}
		for _, a := range as {
			a.v.Turns = append(a.v.Turns, TurnPoint{TurnID: t.ID, RunID: t.RunID, Agent: agentKey(t), Start: t.Start,
				DurationMS: t.DurationMS, QueueMS: t.QueueMS, Outcome: string(t.Outcome)})
		}
	}
	out := make([]EndpointView, 0, len(eps))
	for _, a := range eps {
		var q, d []float64
		for _, t := range a.v.Turns {
			if t.QueueMS != nil {
				q = append(q, float64(*t.QueueMS))
			}
			if t.DurationMS != nil {
				d = append(d, float64(*t.DurationMS))
			}
		}
		a.v.Queue, a.v.Duration = quantiles(q), quantiles(d)
		if a.v.Turns == nil {
			a.v.Turns = []TurnPoint{}
		}
		sort.Slice(a.v.Turns, func(i, j int) bool { return a.v.Turns[i].Start.Before(a.v.Turns[j].Start) })
		if len(a.v.Turns) > 500 {
			a.v.Turns = a.v.Turns[len(a.v.Turns)-500:]
		}
		out = append(out, *a.v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Endpoint != out[j].Endpoint {
			return out[i].Endpoint < out[j].Endpoint
		}
		return out[i].Profile < out[j].Profile
	})
	return out
}

func (s *Server) endpoints(ctx context.Context, from, to time.Time) ([]EndpointView, error) {
	ms, ok := s.Store.(store.MetricsStore)
	if !ok {
		return []EndpointView{}, nil
	}
	pts, err := ms.MetricPoints(ctx, store.MetricQuery{Since: from})
	if err != nil {
		return nil, err
	}
	kept := pts[:0]
	for _, p := range pts {
		if !p.Time.After(to) {
			kept = append(kept, p)
		}
	}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Endpoint: "*", Since: from, Until: to, Limit: 10000})
	if err != nil {
		return nil, err
	}
	calls, err := s.inferenceCalls(ctx, store.InferenceCallFilter{Since: from, Until: to})
	if err != nil {
		return nil, err
	}
	return attachCalls(BuildEndpoints(kept, turns), calls), nil
}

func (s *Server) inference(w http.ResponseWriter, r *http.Request) {
	now, err := asOf(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	window, err := windowParam(r, time.Hour)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	eps, err := s.endpoints(r.Context(), now.Add(-window), now)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, InferenceView{At: now, From: now.Add(-window), Endpoints: eps})
}
