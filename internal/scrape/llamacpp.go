package scrape

import (
	"encoding/json"
	"io"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// llama.cpp metric names (server --metrics), as observed on build b11719.
// The field inventory is in docs/spike/telemetry-inventory.md.
const (
	llamaPromptTokens   = "llamacpp:prompt_tokens_total"
	llamaPromptCached   = "llamacpp:prompt_tokens_cached_total"
	llamaPromptSeconds  = "llamacpp:prompt_seconds_total"
	llamaGenTokens      = "llamacpp:tokens_predicted_total"
	llamaGenSeconds     = "llamacpp:tokens_predicted_seconds_total"
	llamaProcessing     = "llamacpp:requests_processing"
	llamaDeferred       = "llamacpp:requests_deferred"
	llamaBusyPerDecode  = "llamacpp:n_busy_slots_per_decode"
	llamaDraftTokens    = "llamacpp:spec_decode_num_draft_tokens_total"
	llamaAcceptedTokens = "llamacpp:spec_decode_num_accepted_tokens_total"
)

// LlamaSnapshot is one scrape of a llama.cpp server.
type LlamaSnapshot struct {
	Time    time.Time
	Metrics map[string]float64 // unlabelled samples by name
	Slots   []LlamaSlot        // from /slots, optional
}

// LlamaSlot is the subset of a /slots entry we use.
type LlamaSlot struct {
	ID           int  `json:"id"`
	NCtx         int  `json:"n_ctx"`
	Speculative  bool `json:"speculative"`
	IsProcessing bool `json:"is_processing"`
	NPrompt      int  `json:"n_prompt_tokens"`
	NextToken    []struct {
		NDecoded int `json:"n_decoded"`
	} `json:"next_token"`
}

// ParseSlots decodes a /slots response.
func ParseSlots(r io.Reader) ([]LlamaSlot, error) {
	return decodeArray[LlamaSlot](json.NewDecoder(r))
}

// SnapshotFromPoints builds a snapshot from parsed points.
func SnapshotFromPoints(pts []model.MetricPoint, slots []LlamaSlot) LlamaSnapshot {
	s := LlamaSnapshot{Metrics: map[string]float64{}, Slots: slots}
	for _, p := range pts {
		if len(p.Labels) <= 1 { // only the endpoint label
			s.Metrics[p.Name] = p.Value
		}
		s.Time = p.Time
	}
	return s
}

// LlamaHealth is the inference-health view for one llama.cpp endpoint
// (DESIGN.md §6.2). Ratios are NaN-free: -1 means "no data in window".
type LlamaHealth struct {
	TotalSlots       int     `json:"total_slots"`
	BusySlots        int     `json:"busy_slots"`
	Processing       float64 `json:"requests_processing"`
	Deferred         float64 `json:"requests_deferred"`
	BusyPerDecode    float64 `json:"busy_slots_per_decode"`
	PromptTokPerSec  float64 `json:"prompt_tokens_per_sec"` // prefill throughput while busy
	GenTokPerSec     float64 `json:"gen_tokens_per_sec"`    // decode throughput while busy
	PrefixCacheRatio float64 `json:"prefix_cache_hit_ratio"`
	SpecAcceptance   float64 `json:"spec_decode_acceptance"`
	ContextPressure  float64 `json:"context_pressure"` // max over slots of used/n_ctx
}

func ratio(num, den float64) float64 {
	if den <= 0 {
		return -1
	}
	return num / den
}

// Health derives the health view. With prev == nil, rates and ratios are
// computed over the counters' lifetime; otherwise over the window prev→cur.
// A counter reset (cur < prev) falls back to lifetime values.
func Health(prev *LlamaSnapshot, cur LlamaSnapshot) LlamaHealth {
	d := func(name string) float64 {
		c := cur.Metrics[name]
		if prev == nil {
			return c
		}
		if p, ok := prev.Metrics[name]; ok && c >= p {
			return c - p
		}
		return c
	}
	h := LlamaHealth{
		TotalSlots:       len(cur.Slots),
		Processing:       cur.Metrics[llamaProcessing],
		Deferred:         cur.Metrics[llamaDeferred],
		BusyPerDecode:    cur.Metrics[llamaBusyPerDecode],
		PromptTokPerSec:  ratio(d(llamaPromptTokens), d(llamaPromptSeconds)),
		GenTokPerSec:     ratio(d(llamaGenTokens), d(llamaGenSeconds)),
		PrefixCacheRatio: ratio(d(llamaPromptCached), d(llamaPromptCached)+d(llamaPromptTokens)),
		SpecAcceptance:   ratio(d(llamaAcceptedTokens), d(llamaDraftTokens)),
		ContextPressure:  -1,
	}
	for _, s := range cur.Slots {
		if s.IsProcessing {
			h.BusySlots++
		}
		if s.NCtx > 0 {
			used := s.NPrompt
			if len(s.NextToken) > 0 {
				used += s.NextToken[0].NDecoded
			}
			if p := float64(used) / float64(s.NCtx); p > h.ContextPressure {
				h.ContextPressure = p
			}
		}
	}
	return h
}

// llama.cpp /slots-derived metric names (the server exports no KV usage
// gauge, so context pressure comes from polling /slots next to /metrics).
const (
	LlamaSlotsTotal      = "llamacpp:slots_total"
	LlamaSlotsBusy       = "llamacpp:slots_busy"
	LlamaContextPressure = "llamacpp:context_pressure" // max over slots of used/n_ctx
	LlamaSlotCtxUsed     = "llamacpp:slot_context_used_tokens"
	LlamaSlotCtx         = "llamacpp:slot_context_tokens"
	LlamaSlotBusy        = "llamacpp:slot_busy"
)

// SlotPoints turns a /slots response into gauge points: per-slot context
// size, used context and busy flag (label slot), and per-endpoint totals.
func SlotPoints(slots []LlamaSlot, endpoint string, at time.Time) []model.MetricPoint {
	h := Health(nil, LlamaSnapshot{Slots: slots})
	out := make([]model.MetricPoint, 0, 3+3*len(slots))
	pt := func(name string, v float64, labels map[string]string) {
		out = append(out, model.MetricPoint{Name: name, Runtime: "llamacpp", Time: at, Value: v, Labels: labels, Scraped: true})
	}
	for _, s := range slots {
		l := map[string]string{"endpoint": endpoint, "slot": strconv.Itoa(s.ID)}
		used := s.NPrompt
		if len(s.NextToken) > 0 {
			used += s.NextToken[0].NDecoded
		}
		busy := 0.0
		if s.IsProcessing {
			busy = 1
		}
		pt(LlamaSlotCtx, float64(s.NCtx), l)
		pt(LlamaSlotCtxUsed, float64(used), l)
		pt(LlamaSlotBusy, busy, l)
	}
	ep := map[string]string{"endpoint": endpoint}
	pt(LlamaSlotsTotal, float64(h.TotalSlots), ep)
	pt(LlamaSlotsBusy, float64(h.BusySlots), ep)
	if h.ContextPressure >= 0 {
		pt(LlamaContextPressure, h.ContextPressure, ep)
	}
	return out
}

// Volume is the token count behind an inference-health ratio over prev→cur:
// drafted tokens for spec_decode_acceptance, cached plus uncached prompt
// tokens for prefix_cache_hit_ratio. A counter reset counts from zero.
func Volume(prev *LlamaSnapshot, cur LlamaSnapshot, signal string) float64 {
	d := func(name string) float64 {
		c := cur.Metrics[name]
		if p, ok := prev.Metrics[name]; ok && c >= p {
			return c - p
		}
		return c
	}
	switch signal {
	case "spec_decode_acceptance":
		return d(llamaDraftTokens)
	case "prefix_cache_hit_ratio":
		return d(llamaPromptCached) + d(llamaPromptTokens)
	}
	return 0
}
