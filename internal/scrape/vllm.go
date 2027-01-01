package scrape

import (
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// vLLM metric names (V1 engine, `vllm:` prefix, labels model_name and
// engine). Older names are listed after the current one and used when the
// current one is absent. Written against the documented names (DESIGN.md
// §6.2) with a synthetic fixture (testdata/vllm); no vLLM server was
// available for a real capture.
var (
	vllmRunning     = []string{"vllm:num_requests_running"}
	vllmWaiting     = []string{"vllm:num_requests_waiting"}
	vllmKVUsage     = []string{"vllm:kv_cache_usage_perc", "vllm:gpu_cache_usage_perc"}
	vllmPreemptions = []string{"vllm:num_preemptions_total", "vllm:num_preemptions"}
	vllmPromptTok   = []string{"vllm:prompt_tokens_total"}
	vllmGenTok      = []string{"vllm:generation_tokens_total"}
	vllmPrefixQ     = []string{"vllm:prefix_cache_queries_total", "vllm:gpu_prefix_cache_queries_total", "vllm:gpu_prefix_cache_queries"}
	vllmPrefixH     = []string{"vllm:prefix_cache_hits_total", "vllm:gpu_prefix_cache_hits_total", "vllm:gpu_prefix_cache_hits"}
	vllmDraftTok    = []string{"vllm:spec_decode_num_draft_tokens_total"}
	vllmAcceptTok   = []string{"vllm:spec_decode_num_accepted_tokens_total"}
	vllmTTFT        = []string{"vllm:time_to_first_token_seconds"}
	vllmITL         = []string{"vllm:inter_token_latency_seconds", "vllm:time_per_output_token_seconds"}
	vllmQueue       = []string{"vllm:request_queue_time_seconds"}
	vllmPrefill     = []string{"vllm:request_prefill_time_seconds"}
	vllmDecode      = []string{"vllm:request_decode_time_seconds"}
)

// Snapshot is one scrape of a server with several series per metric
// (e.g. vLLM's model_name/engine labels, one series per engine). Metrics
// holds each metric summed over its series (counters, queue lengths) and
// Max its largest series (utilisation ratios, where a sum is meaningless).
type Snapshot struct {
	Time    time.Time
	Metrics map[string]float64
	Max     map[string]float64
}

// SummedSnapshot builds a Snapshot from parsed points. Parse already
// reduces histograms to _sum and _count.
func SummedSnapshot(pts []model.MetricPoint) Snapshot {
	s := Snapshot{Metrics: map[string]float64{}, Max: map[string]float64{}}
	for _, p := range pts {
		s.Metrics[p.Name] += p.Value
		if m, ok := s.Max[p.Name]; !ok || p.Value > m {
			s.Max[p.Name] = p.Value
		}
		s.Time = p.Time
	}
	return s
}

func (s Snapshot) first(names []string, suffix string) (float64, bool) {
	for _, n := range names {
		if v, ok := s.Metrics[n+suffix]; ok {
			return v, true
		}
	}
	return 0, false
}

// VLLMHealth is the inference-health view for one vLLM endpoint
// (DESIGN.md §6.2). Ratios and means are -1 when the window has no data.
type VLLMHealth struct {
	Running          float64 `json:"requests_running"`
	Waiting          float64 `json:"requests_waiting"`
	KVCacheUsage     float64 `json:"kv_cache_usage"` // 0..1, busiest engine
	Preemptions      float64 `json:"preemptions"`    // in window
	PromptTokPerSec  float64 `json:"prompt_tokens_per_sec"`
	GenTokPerSec     float64 `json:"gen_tokens_per_sec"`
	PrefixCacheRatio float64 `json:"prefix_cache_hit_ratio"`
	SpecAcceptance   float64 `json:"spec_decode_acceptance"`
	MeanTTFTMs       float64 `json:"mean_ttft_ms"`
	MeanITLMs        float64 `json:"mean_itl_ms"`
	MeanQueueMs      float64 `json:"mean_queue_ms"`
	MeanPrefillMs    float64 `json:"mean_prefill_ms"`
	MeanDecodeMs     float64 `json:"mean_decode_ms"`
}

// VLLMHealthFrom derives the health view. With prev == nil, counters are
// taken over their lifetime and token rates are -1 (no time window);
// otherwise over prev→cur. A counter reset falls back to lifetime values.
func VLLMHealthFrom(prev *Snapshot, cur Snapshot) VLLMHealth {
	d := func(names []string, suffix string) float64 {
		c, _ := cur.first(names, suffix)
		if prev == nil {
			return c
		}
		if p, ok := prev.first(names, suffix); ok && c >= p {
			return c - p
		}
		return c
	}
	gauge := func(names []string) float64 { v, _ := cur.first(names, ""); return v }
	maxGauge := func(names []string) float64 {
		for _, n := range names {
			if v, ok := cur.Max[n]; ok {
				return v
			}
		}
		return 0
	}
	meanMs := func(names []string) float64 {
		return ratio(d(names, "_sum")*1000, d(names, "_count"))
	}
	h := VLLMHealth{
		Running:          gauge(vllmRunning),
		Waiting:          gauge(vllmWaiting),
		KVCacheUsage:     maxGauge(vllmKVUsage),
		Preemptions:      d(vllmPreemptions, ""),
		PromptTokPerSec:  -1,
		GenTokPerSec:     -1,
		PrefixCacheRatio: ratio(d(vllmPrefixH, ""), d(vllmPrefixQ, "")),
		SpecAcceptance:   ratio(d(vllmAcceptTok, ""), d(vllmDraftTok, "")),
		MeanTTFTMs:       meanMs(vllmTTFT),
		MeanITLMs:        meanMs(vllmITL),
		MeanQueueMs:      meanMs(vllmQueue),
		MeanPrefillMs:    meanMs(vllmPrefill),
		MeanDecodeMs:     meanMs(vllmDecode),
	}
	if prev != nil && cur.Time.After(prev.Time) {
		secs := cur.Time.Sub(prev.Time).Seconds()
		h.PromptTokPerSec = d(vllmPromptTok, "") / secs
		h.GenTokPerSec = d(vllmGenTok, "") / secs
	}
	return h
}
