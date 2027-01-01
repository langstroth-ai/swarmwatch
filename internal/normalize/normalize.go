// Package normalize is swarmwatch's "genainorm" stage: it turns OTLP pdata
// from any runtime into model records with a fixed vocabulary (DESIGN.md
// §5.4, §6.1).
//
// Runtime-specific knowledge lives in small per-runtime mappers (claude.go,
// copilot.go). Everything else falls back to the OTel GenAI semantic
// conventions. The field inventory these mappers were written against is in
// docs/spike/telemetry-inventory.md; every mapper has a golden fixture under
// testdata/otlp.
package normalize

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// SchemaTarget is the GenAI semantic-conventions version we normalise to.
const SchemaTarget = "gen-ai/1.42.0"

// attrs is a flattened attribute view: resource attributes overlaid by
// record attributes. Values are stringified; arrays become JSON.
type attrs map[string]string

func flatten(dst attrs, m pcommon.Map) {
	m.Range(func(k string, v pcommon.Value) bool {
		dst[k] = valueString(v)
		return true
	})
}

func valueString(v pcommon.Value) string {
	switch v.Type() {
	case pcommon.ValueTypeStr:
		return v.Str()
	case pcommon.ValueTypeSlice, pcommon.ValueTypeMap:
		b, _ := json.Marshal(v.AsRaw())
		return string(b)
	default:
		return v.AsString()
	}
}

func (a attrs) first(keys ...string) string {
	for _, k := range keys {
		if v, ok := a[k]; ok && v != "" {
			return v
		}
	}
	return ""
}

func (a attrs) int(keys ...string) (int64, bool) {
	for _, k := range keys {
		if v, ok := a[k]; ok && v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				return n, true
			}
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return int64(f), true
			}
		}
	}
	return 0, false
}

func (a attrs) float(keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := a[k]; ok && v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

// runtimeOf identifies the emitting runtime from resource attributes.
func runtimeOf(res attrs) string {
	switch name := res["service.name"]; {
	case name == "claude-code":
		return model.RuntimeClaudeCode
	case name == "github-copilot" || strings.HasPrefix(name, "copilot"):
		return model.RuntimeCopilotCLI
	case name == "ligus" || strings.HasPrefix(name, "ligus-"),
		name == "hive" || strings.HasPrefix(name, "hive-"): // the Ligus crate service names (hive-cli, ...)
		return model.RuntimeLigus
	case name == "codex" || strings.HasPrefix(name, "codex_") || strings.HasPrefix(name, "codex-"):
		return model.RuntimeCodex
	case name == "gemini-cli" || name == "gemini_cli":
		return model.RuntimeGeminiCLI
	case name == "agy":
		return model.RuntimeAgy
	case name == model.RuntimeWrap:
		return model.RuntimeWrap
	case res["swarmwatch.runtime.name"] != "":
		return res["swarmwatch.runtime.name"]
	case name != "":
		return name
	}
	return model.RuntimeUnknown
}

// mapper holds runtime-specific normalisation.
type mapper interface {
	span(sp *model.Span, a attrs)
	event(ev *model.Event, a attrs)
}

func mapperFor(runtime string) mapper {
	switch runtime {
	case model.RuntimeClaudeCode:
		return claudeMapper{}
	case model.RuntimeCopilotCLI:
		return copilotMapper{}
	case model.RuntimeCodex:
		return codexMapper{}
	case model.RuntimeGeminiCLI:
		return geminiMapper{}
	}
	// Everything else, including agy (whose spans swarmwatch wrap writes
	// in the GenAI conventions), uses the plain conventions.
	return genaiMapper{}
}

// spanEventMapper is implemented by mappers whose runtime reports signals
// as span events rather than logs (Copilot CLI). It returns false for span
// events that should not become model events.
type spanEventMapper interface {
	spanEvent(ev *model.Event, sp *model.Span, a attrs) bool
}

// logFilter is implemented by mappers whose runtime logs high-volume
// records that carry nothing swarmwatch uses (Codex streams one log record
// per token delta). keepLog runs after event and returns false to drop the
// record before it is stored.
type logFilter interface {
	keepLog(ev *model.Event, a attrs) bool
}

// TracesBatch normalises a trace payload into spans plus the events some
// runtimes report as span events (e.g. Copilot's session.shutdown).
func TracesBatch(td ptrace.Traces) model.Batch {
	return model.Batch{Spans: Traces(td), Events: SpanEvents(td)}
}

// SpanEvents returns the span events of td that carry a signal for their
// runtime, as model events tied to their span (trace and span id). Span
// events of runtimes without a span-event mapper are ignored.
func SpanEvents(td ptrace.Traces) []model.Event {
	var out []model.Event
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		rs := rss.At(i)
		res := attrs{}
		flatten(res, rs.Resource().Attributes())
		rt := runtimeOf(res)
		mp := mapperFor(rt)
		sem, ok := mp.(spanEventMapper)
		if !ok {
			continue
		}
		sss := rs.ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			spans := sss.At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				ps := spans.At(k)
				if ps.Events().Len() == 0 {
					continue
				}
				sa := attrs{}
				flatten(sa, rs.Resource().Attributes())
				flatten(sa, ps.Attributes())
				sp := model.Span{TraceID: ps.TraceID().String(), SpanID: ps.SpanID().String(), Name: ps.Name(), Runtime: rt}
				mp.span(&sp, sa)
				evs := ps.Events()
				for e := 0; e < evs.Len(); e++ {
					pe := evs.At(e)
					a := attrs{}
					flatten(a, rs.Resource().Attributes())
					flatten(a, pe.Attributes())
					ev := model.Event{Name: pe.Name(), Runtime: rt, Time: pe.Timestamp().AsTime(),
						TraceID: sp.TraceID, SpanID: sp.SpanID, SessionID: sp.SessionID, AgentID: sp.AgentID}
					if !sem.spanEvent(&ev, &sp, a) {
						continue
					}
					ev.Attributes = a
					out = append(out, ev)
				}
			}
		}
	}
	return out
}

// inheritTraceSessions fills an empty SessionID from another span of the
// same trace and runtime in the same payload. Runtimes such as Codex stamp
// the conversation id on only some spans of a turn's trace.
func inheritTraceSessions(spans []model.Span) {
	type key struct{ rt, trace string }
	sess := map[key]string{}
	for i := range spans {
		if s := spans[i].SessionID; s != "" {
			sess[key{spans[i].Runtime, spans[i].TraceID}] = s
		}
	}
	for i := range spans {
		if spans[i].SessionID == "" {
			spans[i].SessionID = sess[key{spans[i].Runtime, spans[i].TraceID}]
		}
	}
}

// Traces normalises a trace payload.
func Traces(td ptrace.Traces) []model.Span {
	var out []model.Span
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		rs := rss.At(i)
		res := attrs{}
		flatten(res, rs.Resource().Attributes())
		rt := runtimeOf(res)
		mp := mapperFor(rt)
		sss := rs.ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			spans := sss.At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				ps := spans.At(k)
				a := attrs{}
				flatten(a, rs.Resource().Attributes())
				flatten(a, ps.Attributes())
				sp := model.Span{
					TraceID:     ps.TraceID().String(),
					SpanID:      ps.SpanID().String(),
					Name:        ps.Name(),
					Runtime:     rt,
					Start:       ps.StartTimestamp().AsTime(),
					End:         ps.EndTimestamp().AsTime(),
					StatusError: ps.Status().Code() == ptrace.StatusCodeError,
				}
				if !ps.ParentSpanID().IsEmpty() {
					sp.ParentSpanID = ps.ParentSpanID().String()
				}
				mp.span(&sp, a)
				if sp.StatusError && sp.Outcome == model.OutcomeUnknown {
					sp.Outcome = model.OutcomeError
				}
				if sp.Outcome == model.OutcomeError && a[model.ErrorTypeAttr] == "" {
					a[model.ErrorTypeAttr] = "_OTHER" // semconv fallback when the source gave no class
				}
				sp.Attributes = a
				out = append(out, sp)
			}
		}
	}
	inheritTraceSessions(out)
	return out
}

// Logs normalises a log payload into events.
func Logs(ld plog.Logs) []model.Event {
	var out []model.Event
	rls := ld.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		rl := rls.At(i)
		res := attrs{}
		flatten(res, rl.Resource().Attributes())
		rt := runtimeOf(res)
		mp := mapperFor(rt)
		sls := rl.ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				lr := lrs.At(k)
				a := attrs{}
				flatten(a, rl.Resource().Attributes())
				flatten(a, lr.Attributes())
				ts := lr.Timestamp()
				if ts == 0 {
					ts = lr.ObservedTimestamp()
				}
				ev := model.Event{
					Name:    lr.EventName(),
					Runtime: rt,
					Time:    ts.AsTime(),
				}
				if !lr.TraceID().IsEmpty() {
					ev.TraceID = lr.TraceID().String()
				}
				if !lr.SpanID().IsEmpty() {
					ev.SpanID = lr.SpanID().String()
				}
				if ev.Name == "" && lr.Body().Type() == pcommon.ValueTypeStr && bodyEventName(lr.Body().Str(), res["service.name"]) {
					ev.Name = lr.Body().Str()
				}
				mp.event(&ev, a)
				if f, ok := mp.(logFilter); ok && !f.keepLog(&ev, a) {
					continue
				}
				ev.Attributes = a
				out = append(out, ev)
			}
		}
	}
	return out
}

// eventNamespaces are the event-name namespaces of the runtimes swarmwatch
// knows; a log body is read as an event name only under one of them or
// under the sender's own service name.
var eventNamespaces = map[string]bool{
	"claude_code": true, "codex": true, "gemini_cli": true, "github": true, "copilot": true,
	"swarmwatch": true, "gen_ai": true, "ligus": true, "agy": true,
}

// bodyEventName reports whether a log body without an event name is the
// event name (older runtimes put it there): identifier-shaped, dotted, and
// under a known namespace or the service's own (my-agent -> my_agent.*).
// Anything else may be free text from a logging bridge, or an identifier
// that is really content, and is not used.
func bodyEventName(body, service string) bool {
	if !eventNameLike(body) {
		return false
	}
	i := strings.IndexByte(body, '.')
	if i <= 0 || i == len(body)-1 {
		return false
	}
	ns := body[:i]
	if eventNamespaces[ns] {
		return true
	}
	svc := strings.ToLower(strings.NewReplacer("-", "_", ".", "_").Replace(service))
	return svc != "" && ns == svc
}

// eventNameLike reports whether a log body is shaped like an event name
// (claude_code.api_request) rather than free text: a plain logging bridge
// puts the message itself in the body, and that may quote a prompt.
func eventNameLike(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-', c == ':', c == '/':
		default:
			return false
		}
	}
	return true
}

// Metrics normalises a metric payload. Histograms are reduced to their
// count and sum (as "<name>.count" / "<name>.sum") — enough for rates and
// means; full distributions stay in the user's TSDB.
func Metrics(md pmetric.Metrics) []model.MetricPoint {
	var out []model.MetricPoint
	rms := md.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		rm := rms.At(i)
		res := attrs{}
		flatten(res, rm.Resource().Attributes())
		rt := runtimeOf(res)
		sms := rm.ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				out = appendMetric(out, ms.At(k), rt)
			}
		}
	}
	return out
}

func labelsOf(m pcommon.Map) map[string]string {
	if m.Len() == 0 {
		return nil
	}
	l := attrs{}
	flatten(l, m)
	return l
}

func temporality(t pmetric.AggregationTemporality) string {
	switch t {
	case pmetric.AggregationTemporalityDelta:
		return "delta"
	case pmetric.AggregationTemporalityCumulative:
		return "cumulative"
	}
	return ""
}

func numberValue(dp pmetric.NumberDataPoint) float64 {
	if dp.ValueType() == pmetric.NumberDataPointValueTypeInt {
		return float64(dp.IntValue())
	}
	return dp.DoubleValue()
}

func appendMetric(out []model.MetricPoint, m pmetric.Metric, rt string) []model.MetricPoint {
	switch m.Type() {
	case pmetric.MetricTypeSum:
		dps := m.Sum().DataPoints()
		tmp := temporality(m.Sum().AggregationTemporality())
		for i := 0; i < dps.Len(); i++ {
			dp := dps.At(i)
			out = append(out, model.MetricPoint{Name: m.Name(), Runtime: rt, Time: dp.Timestamp().AsTime(),
				Value: numberValue(dp), Temporality: tmp, Labels: labelsOf(dp.Attributes())})
		}
	case pmetric.MetricTypeGauge:
		dps := m.Gauge().DataPoints()
		for i := 0; i < dps.Len(); i++ {
			dp := dps.At(i)
			out = append(out, model.MetricPoint{Name: m.Name(), Runtime: rt, Time: dp.Timestamp().AsTime(),
				Value: numberValue(dp), Labels: labelsOf(dp.Attributes())})
		}
	case pmetric.MetricTypeHistogram:
		dps := m.Histogram().DataPoints()
		tmp := temporality(m.Histogram().AggregationTemporality())
		for i := 0; i < dps.Len(); i++ {
			dp := dps.At(i)
			l := labelsOf(dp.Attributes())
			t := dp.Timestamp().AsTime()
			out = append(out,
				model.MetricPoint{Name: m.Name() + ".count", Runtime: rt, Time: t, Value: float64(dp.Count()), Temporality: tmp, Labels: l},
				model.MetricPoint{Name: m.Name() + ".sum", Runtime: rt, Time: t, Value: dp.Sum(), Temporality: tmp, Labels: l})
		}
	}
	return out
}

// usageFromGenAI reads the standard gen_ai.usage.* attributes. Per the GenAI
// conventions input_tokens includes cached tokens; swarmwatch's
// Usage.InputTokens is the uncached remainder, so cache reads and writes are
// subtracted here (clamped at zero).
func usageFromGenAI(a attrs) (model.Usage, bool) {
	in, ok1 := a.int("gen_ai.usage.input_tokens")
	out, ok2 := a.int("gen_ai.usage.output_tokens")
	cr, _ := a.int("gen_ai.usage.cache_read.input_tokens", "gen_ai.usage.cache_read_input_tokens")
	cw, _ := a.int("gen_ai.usage.cache_write.input_tokens", "gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.cache_creation_input_tokens")
	rs, _ := a.int("gen_ai.usage.reasoning.output_tokens")
	if !ok1 && !ok2 {
		return model.Usage{}, false
	}
	unc := in - cr - cw
	if unc < 0 {
		unc = 0
	}
	return model.Usage{InputTokens: unc, OutputTokens: out, CacheReadTokens: cr, CacheWriteTokens: cw, ReasoningTokens: rs, Reported: true}, true
}

// genaiMapper applies the plain GenAI conventions.
type genaiMapper struct{}

func kindFromOperation(op string) model.Kind {
	switch op {
	case "invoke_agent", "create_agent":
		return model.KindInvokeAgent
	case "invoke_workflow":
		return model.KindInvokeWorkflow
	case "chat", "text_completion", "generate_content", "embeddings":
		return model.KindChat
	case "execute_tool":
		return model.KindExecuteTool
	}
	return model.KindOther
}

func (genaiMapper) span(sp *model.Span, a attrs) {
	// gen_ai.system is the pre-1.37 name of gen_ai.provider.name.
	if a["gen_ai.provider.name"] == "" && a["gen_ai.system"] != "" {
		a["gen_ai.provider.name"] = a["gen_ai.system"]
	}
	sp.Kind = kindFromOperation(a["gen_ai.operation.name"])
	sp.SessionID = a.first("session.id", "gen_ai.conversation.id")
	sp.AgentID = a.first("gen_ai.agent.id", "swarmwatch.agent.id")
	sp.ParentAgent = a.first("swarmwatch.run.parent_id")
	sp.AgentName = a.first("gen_ai.agent.name")
	sp.Model = a.first("gen_ai.response.model", "gen_ai.request.model")
	sp.ToolName = a.first("gen_ai.tool.name")
	if sp.Kind == model.KindChat {
		sp.Usage, _ = usageFromGenAI(a)
	}
	sp.Outcome = genaiOutcome(a)
}

func (genaiMapper) event(ev *model.Event, a attrs) {
	ev.SessionID = a.first("session.id", "gen_ai.conversation.id")
	ev.AgentID = a.first("gen_ai.agent.id")
	ev.Model = a.first("gen_ai.response.model", "gen_ai.request.model")
}

// Accumulator is an ingest sink that normalises everything it receives into
// one in-memory batch. Tests and the replay tool use it.
type Accumulator struct {
	mu sync.Mutex
	B  model.Batch
}

// ConsumeTraces implements ingest.Sink.
func (a *Accumulator) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	b := TracesBatch(td)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.B.Spans = append(a.B.Spans, b.Spans...)
	a.B.Events = append(a.B.Events, b.Events...)
	return nil
}

// ConsumeMetrics implements ingest.Sink.
func (a *Accumulator) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	m := Metrics(md)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.B.Metrics = append(a.B.Metrics, m...)
	return nil
}

// ConsumeLogs implements ingest.Sink.
func (a *Accumulator) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	e := Logs(ld)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.B.Events = append(a.B.Events, e...)
	return nil
}
