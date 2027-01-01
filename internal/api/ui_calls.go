package api

// Inference calls from gateways and proxies:
//
//	GET /api/v1/inference?window=   each endpoint also carries the calls a gateway
//	                                reported for it (calls, tokens, TTFT, routes,
//	                                outcomes, the latest calls); workers that match
//	                                no scrape target get an endpoint of their own
//	GET /api/v1/runs/{id}/inference the calls that share a trace with run {id}
//	                                (a forwarded traceparent), each tied to the run's
//	                                model-call span it served
//
// A call is a model-call span with no agent session from a source that is
// not an agent runtime (store.InferenceStore). Only names, counts and
// timings are read; content never reaches the store.
//
// A call's worker (server.address) joins a scrape target when it equals
// the target's name, its URL's host or host:port, or one of the target's
// "aliases" (scrape config); otherwise the worker is shown under its own
// name.

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Gateway attributes read from inference-call spans. The rdnagw.* keys
// are one gateway's; any gateway may send them under its own namespace
// (route, retries, outcome, matched_blocks are read by leaf name).
const (
	attrTTFT      = "gen_ai.server.time_to_first_token" // seconds
	attrOperation = "gen_ai.operation.name"
)

// InferenceCall is one request a gateway or proxy served. Names, counts
// and timings only.
type InferenceCall struct {
	TraceID      string    `json:"trace_id"`
	SpanID       string    `json:"span_id"`
	ParentSpanID string    `json:"parent_span_id,omitempty"`
	Start        time.Time `json:"start"`
	DurationMS   int64     `json:"duration_ms"`
	// Gateway is the reporting service (service.name) and GatewayHost the
	// machine it runs on (host.name).
	Gateway     string `json:"gateway"`
	GatewayHost string `json:"gateway_host,omitempty"`
	// Worker is the server that answered (server.address); Endpoint the
	// scrape target it maps to, and Host that endpoint's machine.
	Worker        string `json:"worker,omitempty"`
	Endpoint      string `json:"endpoint,omitempty"`
	Host          string `json:"host,omitempty"`
	Operation     string `json:"operation,omitempty"`
	Model         string `json:"model,omitempty"`
	Route         string `json:"route,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
	Failed        bool   `json:"failed,omitempty"`
	Retries       int64  `json:"retries,omitempty"`
	MatchedBlocks int64  `json:"matched_blocks,omitempty"`
	TTFTMS        *int64 `json:"ttft_ms,omitempty"`
	InputTokens   int64  `json:"input_tokens,omitempty"`
	OutputTokens  int64  `json:"output_tokens,omitempty"`
	// ForSpanID is the run's model-call span this call served
	// (/runs/{id}/inference only).
	ForSpanID string `json:"for_span_id,omitempty"`
}

// CallStats summarises the inference calls of one endpoint or worker.
type CallStats struct {
	Calls        int             `json:"calls"`
	Failed       int             `json:"failed"`
	InputTokens  int64           `json:"input_tokens"`
	OutputTokens int64           `json:"output_tokens"`
	TTFT         Quantiles       `json:"ttft_ms"`
	Duration     Quantiles       `json:"duration_ms"`
	Routes       []NameCount     `json:"routes"`
	Outcomes     []NameCount     `json:"outcomes"`
	Gateways     []string        `json:"gateways"`
	Workers      []string        `json:"workers"`
	Recent       []InferenceCall `json:"recent"` // newest first, at most MaxRecentCalls
}

// NameCount is a name and how often it occurred.
type NameCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// MaxRecentCalls caps CallStats.Recent.
const MaxRecentCalls = 20

// leafAttr reads a gateway attribute by its last dotted segment (route,
// retries, ...) under any non-standard namespace (rdnagw.route).
func leafAttr(a map[string]string, leaf string) string { return a[leafKey(a, leaf)] }

func attrNum(a map[string]string, keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, err := strconv.ParseFloat(a[k], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return v, true
		}
	}
	return 0, false
}

// endpointIndex maps every name of a scrape target (name, URL host and
// host:port, aliases) to the target.
type endpointIndex map[string]EndpointInfo

func newEndpointIndex(eps []EndpointInfo) endpointIndex {
	idx := endpointIndex{}
	for _, e := range eps {
		for _, n := range append([]string{e.Name}, e.Aliases...) {
			if n == "" {
				continue
			}
			if _, ok := idx[strings.ToLower(n)]; !ok {
				idx[strings.ToLower(n)] = e
			}
		}
	}
	return idx
}

func (idx endpointIndex) lookup(names ...string) (EndpointInfo, bool) {
	for _, n := range names {
		if n == "" {
			continue
		}
		if e, ok := idx[strings.ToLower(n)]; ok {
			return e, true
		}
	}
	return EndpointInfo{}, false
}

// CallFromSpan reads an inference call from a session-less model-call span.
func CallFromSpan(s model.Span, idx endpointIndex) InferenceCall {
	a := s.Attributes
	c := InferenceCall{TraceID: s.TraceID, SpanID: s.SpanID, ParentSpanID: s.ParentSpanID, Start: s.Start,
		DurationMS: max(0, s.End.Sub(s.Start).Milliseconds()), Gateway: s.Runtime, GatewayHost: firstNonEmpty(a[rungraph.AttrHostChosen], a[rungraph.AttrHostName]),
		Worker: a["server.address"], Operation: a[attrOperation], Model: s.Model, Route: leafAttr(a, "route"),
		Outcome: firstNonEmpty(leafAttr(a, "outcome"), string(s.Outcome)), Failed: s.StatusError || s.Outcome == model.OutcomeError}
	if c.Operation == "" && s.Kind == model.KindChat {
		c.Operation = "chat"
	}
	if v, ok := attrNum(a, leafKey(a, "retries")); ok {
		c.Retries = int64(v)
	}
	if v, ok := attrNum(a, leafKey(a, "matched_blocks")); ok {
		c.MatchedBlocks = int64(v)
	}
	if v, ok := attrNum(a, attrTTFT); ok && v >= 0 {
		ms := int64(math.Round(v * 1000))
		c.TTFTMS = &ms
	}
	if s.Usage.Reported {
		c.InputTokens = s.Usage.InputTokens + s.Usage.CacheReadTokens + s.Usage.CacheWriteTokens
		c.OutputTokens = s.Usage.OutputTokens
	} else {
		if v, ok := attrNum(a, "gen_ai.usage.input_tokens"); ok {
			c.InputTokens = int64(v)
		}
		if v, ok := attrNum(a, "gen_ai.usage.output_tokens"); ok {
			c.OutputTokens = int64(v)
		}
	}
	port := a["server.port"]
	addr := c.Worker
	if port != "" && addr != "" {
		addr += ":" + port
	}
	if e, ok := idx.lookup(a["swarmwatch.inference.endpoint"], addr, c.Worker); ok {
		c.Endpoint, c.Host = e.Name, e.Host
	}
	return c
}

// leafKey is the key leafAttr reads: leaf itself, else the first key (by
// name, so the choice is stable) ending in "."+leaf outside the standard
// namespaces.
func leafKey(a map[string]string, leaf string) string {
	if _, ok := a[leaf]; ok {
		return leaf
	}
	best := ""
	for k := range a {
		i := strings.LastIndexByte(k, '.')
		if i < 0 || k[i+1:] != leaf {
			continue
		}
		switch k[:i] {
		case "gen_ai", "server", "http", "url", "error", "swarmwatch", "service", "host":
			continue
		}
		if best == "" || k < best {
			best = k
		}
	}
	return best
}

// callKey is the endpoint a call is listed under: its scrape target, else
// its worker, else its gateway.
func callKey(c InferenceCall) string { return firstNonEmpty(c.Endpoint, c.Worker, c.Gateway) }

func counts(m map[string]int) []NameCount {
	out := make([]NameCount, 0, len(m))
	for k, n := range m {
		out = append(out, NameCount{k, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// SummariseCalls groups calls by callKey. calls are newest first. Pure.
func SummariseCalls(calls []InferenceCall) map[string]*CallStats {
	type acc struct {
		st                *CallStats
		ttft, dur         []float64
		routes, outcomes  map[string]int
		gateways, workers map[string]bool
	}
	by := map[string]*acc{}
	for _, c := range calls {
		k := callKey(c)
		a := by[k]
		if a == nil {
			a = &acc{st: &CallStats{Recent: []InferenceCall{}}, routes: map[string]int{}, outcomes: map[string]int{},
				gateways: map[string]bool{}, workers: map[string]bool{}}
			by[k] = a
		}
		a.st.Calls++
		if c.Failed {
			a.st.Failed++
		}
		a.st.InputTokens += c.InputTokens
		a.st.OutputTokens += c.OutputTokens
		if c.TTFTMS != nil {
			a.ttft = append(a.ttft, float64(*c.TTFTMS))
		}
		a.dur = append(a.dur, float64(c.DurationMS))
		if c.Route != "" {
			a.routes[c.Route]++
		}
		if c.Outcome != "" {
			a.outcomes[c.Outcome]++
		}
		a.gateways[c.Gateway] = true
		a.workers[c.Worker] = true
		if len(a.st.Recent) < MaxRecentCalls {
			a.st.Recent = append(a.st.Recent, c)
		}
	}
	out := make(map[string]*CallStats, len(by))
	for k, a := range by {
		a.st.TTFT, a.st.Duration = quantiles(a.ttft), quantiles(a.dur)
		a.st.Routes, a.st.Outcomes = counts(a.routes), counts(a.outcomes)
		a.st.Gateways, a.st.Workers = keys(a.gateways), keys(a.workers)
		out[k] = a.st
	}
	return out
}

// attachCalls adds call summaries to the endpoint views, creating a
// "gateway" view for workers that match no scrape target.
func attachCalls(eps []EndpointView, calls []InferenceCall) []EndpointView {
	stats := SummariseCalls(calls)
	for i := range eps {
		if st, ok := stats[eps[i].Endpoint]; ok {
			eps[i].Calls = st
			delete(stats, eps[i].Endpoint)
		}
	}
	for k, st := range stats {
		eps = append(eps, EndpointView{Endpoint: k, Profile: "gateway", Up: -1, Series: []EndpointSample{}, Turns: []TurnPoint{}, Calls: st})
	}
	sort.SliceStable(eps, func(i, j int) bool {
		if eps[i].Endpoint != eps[j].Endpoint {
			return eps[i].Endpoint < eps[j].Endpoint
		}
		return eps[i].Profile < eps[j].Profile
	})
	return eps
}

func (s *Server) inferenceCalls(ctx context.Context, f store.InferenceCallFilter) ([]InferenceCall, error) {
	is, ok := s.Store.(store.InferenceStore)
	if !ok {
		return nil, nil
	}
	spans, err := is.InferenceCalls(ctx, f)
	if err != nil {
		return nil, err
	}
	idx := newEndpointIndex(s.endpointCatalog())
	out := make([]InferenceCall, 0, len(spans))
	for _, sp := range spans {
		out = append(out, CallFromSpan(sp, idx))
	}
	return out, nil
}

// maxRunTraces bounds the traces one run's inference lookup reads.
const maxRunTraces = 500

// LinkCalls ties each call to the run's model-call span it served: the
// call's parent span when it is one of the run's model calls, or the
// nearest model call above it (the parent may be an HTTP client span inside
// the model call); else the run's model call in the same trace whose time
// range holds the call's start (1 s slack), the nearest start winning; else
// the parent span itself when the run owns it. Calls that match none keep
// ForSpanID empty. Pure.
func LinkCalls(spans []model.Span, calls []InferenceCall) []InferenceCall {
	own := map[string]model.Span{}
	byTrace := map[string][]model.Span{}
	for _, s := range spans {
		own[s.TraceID+"/"+s.SpanID] = s
		if s.Kind == model.KindChat {
			byTrace[s.TraceID] = append(byTrace[s.TraceID], s)
		}
	}
	chatAbove := func(trace, id string) string {
		for hops := 0; id != "" && hops < 64; hops++ {
			s, ok := own[trace+"/"+id]
			if !ok {
				return ""
			}
			if s.Kind == model.KindChat {
				return s.SpanID
			}
			id = s.ParentSpanID
		}
		return ""
	}
	const slack = time.Second
	for i := range calls {
		c := &calls[i]
		if id := chatAbove(c.TraceID, c.ParentSpanID); id != "" {
			c.ForSpanID = id
			continue
		}
		var best time.Duration = -1
		for _, s := range byTrace[c.TraceID] {
			if c.Start.Before(s.Start.Add(-slack)) || c.Start.After(s.End.Add(slack)) {
				continue
			}
			d := c.Start.Sub(s.Start)
			if d < 0 {
				d = -d
			}
			if best < 0 || d < best {
				best, c.ForSpanID = d, s.SpanID
			}
		}
		if c.ForSpanID == "" {
			if _, ok := own[c.TraceID+"/"+c.ParentSpanID]; ok {
				c.ForSpanID = c.ParentSpanID
			}
		}
	}
	return calls
}

func (s *Server) runInference(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.Store.GetRun(ctx, id); err != nil {
		s.fail(w, err)
		return
	}
	spans, err := s.Store.RunSpans(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	seen := map[string]bool{}
	var traces []string
	for _, sp := range spans {
		if !seen[sp.TraceID] && len(traces) < maxRunTraces {
			seen[sp.TraceID] = true
			traces = append(traces, sp.TraceID)
		}
	}
	calls := []InferenceCall{}
	if len(traces) > 0 {
		cs, err := s.inferenceCalls(ctx, store.InferenceCallFilter{TraceIDs: traces, Limit: 10000})
		if err != nil {
			s.fail(w, err)
			return
		}
		if cs != nil {
			calls = LinkCalls(spans, cs)
		}
		sort.Slice(calls, func(i, j int) bool { return calls[i].Start.Before(calls[j].Start) })
	}
	writeJSON(w, map[string]any{"calls": calls})
}
