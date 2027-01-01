// Package ledger writes the cost ledger from stored runs (PLAN.md WS3): one
// row per model call (metered, subscription or local compute), energy rows
// per host and settlement window with a separate idle bucket, and
// roll-ups for the cost API. Rows are append-only; a changed figure is a
// correction row that points at the row it replaces (docs/adr/0004).
package ledger

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
)

// Attribute keys read from normalised records.
const (
	attrRequestID  = "request_id"
	attrPromptID   = "prompt.id"
	attrDurationMS = "duration_ms"
	attrCostUSD    = "cost_usd"
	attrCacheW1h   = "cache_creation_1h_tokens"
	attrNanoAIU    = "github.copilot.nano_aiu"
	attrProvider   = "gen_ai.provider.name"
	attrSystem     = "gen_ai.system"
	attrEndpoint   = "swarmwatch.inference.endpoint"
	attrServerAddr = "server.address"
	attrAgentName  = "agent.name"
)

// turnID is the run graph's id for the turn a turn span opens
// (rungraph.TurnID): the source's swarmwatch.turn.id when it has one (Ligus
// turns: the message id), else the invoke_agent span id. Cost rows keyed by
// it join the turns table directly; ligus_turns.span_id maps back to spans.
func turnID(t *model.Span) string {
	if id := t.Attributes[rungraph.AttrTurnID]; id != "" {
		return id
	}
	return t.SpanID
}

// Call is one model call, counted once even when a runtime reports it as
// both a span and an event (docs/spike/findings.md finding 3).
type Call struct {
	Key       string // unique within the session: req:<id>, span:<trace>/<span>, event:<id>
	Runtime   string
	SessionID string
	RunID     string
	TurnID    string
	AgentName string
	Model     string
	Provider  string
	Endpoint  string
	AccountID string
	Start     time.Time
	End       time.Time
	Usage     model.Usage
	// CacheWrite1hTokens are the cache-write tokens written with a 1-hour
	// TTL (priced higher than 5-minute writes).
	CacheWrite1hTokens int64
	// EstimateUSD is the runtime's own cost estimate (Claude Code
	// cost_usd), when it reported one.
	EstimateUSD float64
	HasEstimate bool
	// NanoAIU is Copilot's per-chat AI-credit cost in nano units.
	NanoAIU float64
	HasAIU  bool
}

// Calls extracts the model calls of one session. spanRun and eventRun are
// the assembler's run tags ("traceID/spanID" → run, event id → run);
// eventIDs is parallel to events. The result is sorted by start time, then
// key, and is deterministic for the same input.
func Calls(spans []model.Span, events []model.Event, eventIDs []string, spanRun, eventRun map[string]string) []Call {
	byID := make(map[string]*model.Span, len(spans))
	for i := range spans {
		byID[spans[i].TraceID+"/"+spans[i].SpanID] = &spans[i]
	}
	turnOf := func(s *model.Span) *model.Span {
		for d := 0; s != nil && d < 256; d++ {
			if s.Kind == model.KindInvokeAgent {
				return s
			}
			s = byID[s.TraceID+"/"+s.ParentSpanID]
		}
		return nil
	}
	// Session-wide fallback account: the most frequent stamped id.
	counts := map[string]int{}
	for i := range spans {
		if a := spans[i].Attributes[model.BillingAccountAttr]; a != "" {
			counts[a]++
		}
	}
	for i := range events {
		if a := events[i].Attributes[model.BillingAccountAttr]; a != "" {
			counts[a]++
		}
	}
	sessionAcct, best := "", 0
	for a, n := range counts {
		if n > best || (n == best && a < sessionAcct) {
			sessionAcct, best = a, n
		}
	}

	calls := map[string]*Call{}
	var order []string
	get := func(key string) (*Call, bool) {
		if c, ok := calls[key]; ok {
			return c, false
		}
		c := &Call{Key: key}
		calls[key] = c
		order = append(order, key)
		return c, true
	}
	for i := range spans {
		s := &spans[i]
		if s.Kind != model.KindChat || !s.Usage.Reported {
			continue
		}
		sk := s.TraceID + "/" + s.SpanID
		key := callKey(s.Attributes[attrRequestID], "span:"+sk)
		c, _ := get(key)
		c.Runtime, c.SessionID = s.Runtime, s.SessionID
		c.Start, c.End = s.Start, s.End
		c.RunID = spanRun[sk]
		if c.Model == "" {
			c.Model = s.Model
		}
		if !c.Usage.Reported {
			c.Usage = s.Usage
		}
		if t := turnOf(s); t != nil {
			c.TurnID = turnID(t)
			if c.AccountID == "" {
				c.AccountID = t.Attributes[model.BillingAccountAttr]
			}
		} else if id := s.Attributes[rungraph.AttrTurnID]; id != "" {
			c.TurnID = id
		}
		if a := s.Attributes[model.BillingAccountAttr]; a != "" {
			c.AccountID = a
		}
		c.AgentName = firstNonEmpty(c.AgentName, s.AgentName)
		c.Provider = firstNonEmpty(c.Provider, s.Attributes[attrProvider], s.Attributes[attrSystem])
		c.Endpoint = firstNonEmpty(c.Endpoint, s.Attributes[attrEndpoint], s.Attributes[attrServerAddr])
		if v, ok := parseF(s.Attributes[attrCostUSD]); ok && !c.HasEstimate {
			c.EstimateUSD, c.HasEstimate = v, true
		}
		if v, ok := parseF(s.Attributes[attrCacheW1h]); ok && c.CacheWrite1hTokens == 0 {
			c.CacheWrite1hTokens = int64(v)
		}
		if v, ok := parseF(s.Attributes[attrNanoAIU]); ok {
			c.NanoAIU, c.HasAIU = v, true
		}
	}
	for i := range events {
		e := &events[i]
		// Any event that reports usage is a model call: Claude Code
		// api_request, Codex sse_event, Gemini CLI api_response, ...
		if !e.Usage.Reported {
			continue
		}
		id := ""
		if i < len(eventIDs) {
			id = eventIDs[i]
		}
		key := callKey(e.Attributes[attrRequestID], "event:"+id)
		c, fresh := get(key)
		if fresh {
			// Events carry only their end time; duration_ms gives the start.
			c.Runtime, c.SessionID = e.Runtime, e.SessionID
			c.End, c.Start = e.Time, e.Time
			if ms, ok := parseF(e.Attributes[attrDurationMS]); ok && ms > 0 {
				c.Start = e.Time.Add(-time.Duration(ms * float64(time.Millisecond)))
			}
			c.Usage = e.Usage
			c.RunID = eventRun[id]
			c.Model = e.Model
			if sp := byID[e.TraceID+"/"+e.SpanID]; sp != nil {
				if t := turnOf(sp); t != nil {
					c.TurnID = turnID(t)
				}
			}
			if c.TurnID == "" && e.Attributes[rungraph.AttrTurnID] != "" {
				c.TurnID = e.Attributes[rungraph.AttrTurnID]
			}
			if c.TurnID == "" && e.Attributes[attrPromptID] != "" {
				c.TurnID = "prompt:" + e.Attributes[attrPromptID]
			}
		}
		if c.RunID == "" {
			c.RunID = eventRun[id]
		}
		if a := e.Attributes[model.BillingAccountAttr]; a != "" && c.AccountID == "" {
			c.AccountID = a
		}
		c.AgentName = firstNonEmpty(c.AgentName, e.Attributes[attrAgentName])
		if v, ok := parseF(e.Attributes[attrCacheW1h]); ok {
			c.CacheWrite1hTokens = int64(v)
		}
		// The event carries the runtime's cost estimate (only it does for
		// Claude Code), so it wins over a span value.
		if v, ok := parseF(e.Attributes[attrCostUSD]); ok {
			c.EstimateUSD, c.HasEstimate = v, true
		} else if e.Usage.CostUSD > 0 {
			c.EstimateUSD, c.HasEstimate = e.Usage.CostUSD, true
		}
	}
	out := make([]Call, 0, len(order))
	for _, k := range order {
		c := calls[k]
		if c.AccountID == "" {
			c.AccountID = sessionAcct
		}
		if c.Provider == "" && c.Runtime == model.RuntimeClaudeCode {
			c.Provider = "anthropic"
		}
		c.Usage.CostUSD = 0
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func callKey(requestID, fallback string) string {
	if requestID != "" {
		return "req:" + requestID
	}
	return fallback
}

func parseF(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v, err == nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
