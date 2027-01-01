// Command demodata writes swarmwatch's built-in demo data into
// internal/demo/data (see package demo):
//
//	go run ./tools/demodata            # regenerate
//	go run ./tools/demodata -check     # fail if the committed files differ
//
// Everything is synthetic and deterministic (fixed ids, a seeded random
// source, timestamps relative to a fixed anchor): no real identities,
// prompts, replies or tool I/O, and no network addresses. The scenario:
//
//   - a release swarm (service demo-swarm) run twice a day for a week: an
//     orchestrator fans out to a planner, coder, tester and reviewer; the
//     planner to two researchers; one researcher to a fetcher (depth 3).
//     The tester fails now and then;
//   - a workflow whose review gate has been waiting a quarter of an hour,
//     with one stage still in flight;
//   - Claude Code sessions on a subscription plan whose five-hour window
//     is at 81 % (with samples for a forecast);
//   - two local inference endpoints (llama.cpp on desk-gpu, vLLM on
//     sff-node) with an hour of readings, the vLLM KV cache climbing to
//     96 %, and turns attributed to them;
//   - two hosts with power readings and a tariff, so energy is priced;
//   - an inference gateway (service demo-gateway on desk-gpu) that reports
//     each local model call it proxied, in the caller's trace, plus rerank
//     calls to a worker that is not scraped;
//   - a resolved alert, and offline calibration items for three agents.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/demo"
	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// anchor is the generator's "now"; the demo shifts it to the present.
var anchor = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

var rng = rand.New(rand.NewPCG(1, 2))

func ago(d time.Duration) time.Time { return anchor.Add(-d) }

func ts(t time.Time) pcommon.Timestamp { return pcommon.NewTimestampFromTime(t) }

// put sets attributes from alternating key/value pairs.
func put(m pcommon.Map, kv ...any) {
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i].(string)
		switch v := kv[i+1].(type) {
		case string:
			m.PutStr(k, v)
		case int:
			m.PutInt(k, int64(v))
		case float64:
			// Rounded like the metric values: arm64 fuses multiply-adds and
			// would otherwise write different last digits than amd64.
			m.PutDouble(k, round(v))
		case bool:
			m.PutBool(k, v)
		case []string:
			s := m.PutEmptySlice(k)
			for _, x := range v {
				s.AppendEmpty().SetStr(x)
			}
		default:
			panic(fmt.Sprintf("attr %s: unsupported %T", k, v))
		}
	}
}

var traceN, spanN uint64

func newTraceID() pcommon.TraceID {
	traceN++
	var id pcommon.TraceID
	id[0], id[1] = 0xde, 0x40
	for i := 0; i < 8; i++ {
		id[15-i] = byte(traceN >> (8 * i))
	}
	return id
}

func newSpanID() pcommon.SpanID {
	spanN++
	var id pcommon.SpanID
	id[0] = 0xd0
	for i := 0; i < 7; i++ {
		id[7-i] = byte(spanN >> (8 * i))
	}
	return id
}

// uuidish is a deterministic UUID-shaped id.
func uuidish(kind byte, n int) string {
	return fmt.Sprintf("de40%02x%02x-0000-4000-8000-%012x", kind, n%256, n)
}

// out collects the telemetry in write order.
type out struct {
	traces  []ptrace.Traces
	logs    []plog.Logs
	metrics []pmetric.Metrics
}

// trace is one trace under one resource.
type trace struct {
	td  ptrace.Traces
	ss  ptrace.ScopeSpans
	id  pcommon.TraceID
	cmn []any // attributes on every span
}

func newTrace(scope string, res []any, cmn ...any) *trace {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	put(rs.Resource().Attributes(), res...)
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName(scope)
	return &trace{td: td, ss: ss, id: newTraceID(), cmn: cmn}
}

func (t *trace) span(parent pcommon.SpanID, name string, start, end time.Time, failed bool, attrs ...any) pcommon.SpanID {
	sp := t.ss.Spans().AppendEmpty()
	id := newSpanID()
	sp.SetTraceID(t.id)
	sp.SetSpanID(id)
	if !parent.IsEmpty() {
		sp.SetParentSpanID(parent)
	}
	sp.SetName(name)
	sp.SetStartTimestamp(ts(start))
	sp.SetEndTimestamp(ts(end))
	if failed {
		sp.Status().SetCode(ptrace.StatusCodeError)
	}
	put(sp.Attributes(), t.cmn...)
	put(sp.Attributes(), attrs...)
	return id
}

// logBatch is one log export under one resource.
type logBatch struct {
	ld plog.Logs
	sl plog.ScopeLogs
}

func newLogs(scope string, res ...any) *logBatch {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	put(rl.Resource().Attributes(), res...)
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName(scope)
	return &logBatch{ld: ld, sl: sl}
}

func (l *logBatch) event(name string, at time.Time, attrs ...any) {
	lr := l.sl.LogRecords().AppendEmpty()
	lr.SetTimestamp(ts(at))
	lr.SetObservedTimestamp(ts(at))
	lr.Body().SetStr(name)
	put(lr.Attributes(), "event.name", name)
	put(lr.Attributes(), attrs...)
}

// --- The release swarm -----------------------------------------------------

const (
	hostDesk  = "desk-gpu"
	hostSFF   = "sff-node"
	epLlama   = "llama-desk"
	epVLLM    = "vllm-sff"
	modelLoc  = "qwen3-coder-30b"
	modelSmal = "qwen2.5-coder-7b"
)

var swarmRes = []any{"service.name", "demo-swarm", "service.version", "0.3.0"}

// busy records when each host was working, for its power readings.
var busy = map[string][][2]time.Time{}

func markBusy(host string, a, b time.Time) { busy[host] = append(busy[host], [2]time.Time{a, b}) }

type swarm struct {
	t       *trace
	session string
	n       int
	t0      time.Time
}

func (s *swarm) at(sec float64) time.Time {
	return s.t0.Add(time.Duration(sec * float64(time.Second)))
}

func (s *swarm) jit(sec float64) float64 { return sec * (0.85 + 0.3*rng.Float64()) }

// agent is one turn of an agent instance (id distinguishes two instances
// of the same agent in one run).
func (s *swarm) agent(parent pcommon.SpanID, name, id, host string, a, b float64, failed bool) pcommon.SpanID {
	attrs := []any{"gen_ai.operation.name", "invoke_agent", "gen_ai.agent.name", name,
		"gen_ai.agent.id", fmt.Sprintf("%s-%03d", id, s.n), "swarmwatch.host.id", host}
	if failed {
		attrs = append(attrs, "error.type", "tests_failed")
	}
	markBusy(host, s.at(a), s.at(b))
	return s.t.span(parent, "invoke_agent "+name, s.at(a), s.at(b), failed, attrs...)
}

// chat is one model call; local calls name their inference endpoint.
func (s *swarm) chat(parent pcommon.SpanID, model, provider, endpoint string, a, b float64, in, outTok, cached int) {
	attrs := []any{"gen_ai.operation.name", "chat", "gen_ai.provider.name", provider,
		"gen_ai.request.model", model, "gen_ai.response.model", model,
		"gen_ai.usage.input_tokens", in, "gen_ai.usage.output_tokens", outTok,
		"gen_ai.response.finish_reasons", []string{"stop"}}
	if cached > 0 {
		attrs = append(attrs, "gen_ai.usage.cache_read.input_tokens", cached)
	}
	if endpoint != "" {
		attrs = append(attrs, "swarmwatch.inference.endpoint", endpoint)
	}
	id := s.t.span(parent, "chat "+model, s.at(a), s.at(b), false, attrs...)
	if endpoint != "" {
		proxied = append(proxied, gwCall{trace: s.t.id, parent: id, start: s.at(a), end: s.at(b), model: model, worker: endpoint,
			in: in + cached, out: outTok})
	}
}

// gwCall is one model call the demo gateway proxied.
type gwCall struct {
	trace      pcommon.TraceID
	parent     pcommon.SpanID
	start, end time.Time
	model      string
	worker     string
	in, out    int
	op, route  string
	outcome    string
}

// proxied collects the swarm's local model calls for the gateway.
var proxied []gwCall

// gateway writes one span per proxied call, as an inference gateway
// exports them: no session, the caller's trace and span as parent, the
// worker as server.address, and route, retries and outcome. Every 4th
// call needed a retry; rerank calls go to a worker nobody scrapes, and
// the last of them failed.
func gateway(o *out) {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	put(rs.Resource().Attributes(), "service.name", "demo-gateway", "host.name", hostDesk)
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("demo-gateway")
	calls := append([]gwCall(nil), proxied...)
	for i := 0; i < 12; i++ {
		at := ago(time.Duration(55-4*i) * time.Minute)
		c := gwCall{trace: newTraceID(), start: at, end: at.Add(time.Duration(80+rng.IntN(60)) * time.Millisecond),
			model: "bge-reranker-v2", worker: "rerank-edge", in: 600 + rng.IntN(400), op: "rerank", route: "rerank", outcome: "ok"}
		if i == 11 {
			c.outcome = "upstream_error"
		}
		calls = append(calls, c)
	}
	for i, c := range calls {
		sp := ss.Spans().AppendEmpty()
		sp.SetTraceID(c.trace)
		sp.SetSpanID(newSpanID())
		if !c.parent.IsEmpty() {
			sp.SetParentSpanID(c.parent)
		}
		op, route, outcome := c.op, c.route, c.outcome
		if op == "" {
			op, route, outcome = "chat", "chat", "ok"
		}
		sp.SetName(op + " " + c.model)
		sp.SetKind(ptrace.SpanKindServer)
		// The gateway sees the request a little after the caller sends it.
		start := c.start.Add(15 * time.Millisecond)
		sp.SetStartTimestamp(ts(start))
		sp.SetEndTimestamp(ts(c.end))
		retries := 0
		if i%4 == 3 && c.op == "" {
			retries = 1
		}
		ttft := 0.08 + 0.4*rng.Float64()
		attrs := []any{"gen_ai.operation.name", op, "gen_ai.request.model", c.model, "gen_ai.response.model", c.model,
			"gen_ai.usage.input_tokens", c.in, "server.address", c.worker,
			"gateway.route", route, "gateway.retries", retries, "gateway.outcome", outcome, "gateway.matched_blocks", rng.IntN(8)}
		if c.op == "" {
			attrs = append(attrs, "gen_ai.usage.output_tokens", c.out, "gen_ai.server.time_to_first_token", ttft)
		}
		if outcome != "ok" {
			sp.Status().SetCode(ptrace.StatusCodeError)
			attrs = append(attrs, "error.type", outcome)
		}
		put(sp.Attributes(), attrs...)
	}
	o.traces = append(o.traces, td)
}

func (s *swarm) tool(parent pcommon.SpanID, name string, a, b float64, failed bool) {
	attrs := []any{"gen_ai.operation.name", "execute_tool", "gen_ai.tool.name", name}
	if failed {
		attrs = append(attrs, "error.type", "tests_failed")
	}
	s.t.span(parent, "execute_tool "+name, s.at(a), s.at(b), failed, attrs...)
}

// swarmRun is one release-swarm run starting at t0 (about 12.5 minutes).
func swarmRun(o *out, n int, t0 time.Time, testerFails bool) time.Time {
	s := &swarm{n: n, t0: t0, session: uuidish(1, n)}
	s.t = newTrace("demo-swarm", swarmRes, "gen_ai.conversation.id", s.session)
	var zero pcommon.SpanID
	k := func(x float64) int { return int(s.jit(x)) }
	end := 750.0
	if testerFails {
		end = 960 // the coder fixes the failure and the tester runs again
	}
	orch := s.agent(zero, "orchestrator", "orchestrator", hostDesk, 0, end, false)
	s.chat(orch, "claude-sonnet-4-6", "anthropic", "", 2, 10, k(9000), k(900), k(6000))

	planner := s.agent(orch, "planner", "planner", hostDesk, 12, 150, false)
	s.chat(planner, modelLoc, "llama.cpp", epLlama, 15, 60, k(6000), k(700), 0)
	ra := s.agent(planner, "researcher", "researcher-a", hostSFF, 20, 120, false)
	s.chat(ra, modelLoc, "llama.cpp", epLlama, 25, 80, k(5000), k(600), 0)
	fetch := s.agent(ra, "fetcher", "fetcher", hostSFF, 85, 115, false)
	s.tool(fetch, "web_fetch", 86, 95, false)
	s.chat(fetch, modelSmal, "vllm", epVLLM, 96, 112, k(3000), k(300), 0)
	rb := s.agent(planner, "researcher", "researcher-b", hostSFF, 22, 100, false)
	s.chat(rb, modelLoc, "llama.cpp", epLlama, 30, 95, k(5500), k(650), 0)
	s.chat(planner, modelLoc, "llama.cpp", epLlama, 120, 145, k(7000), k(500), 0)

	coder := s.agent(orch, "coder", "coder", hostDesk, 160, 520, false)
	s.chat(coder, "claude-sonnet-4-6", "anthropic", "", 165, 230, k(24000), k(3200), k(18000))
	for i := 0; i < 3; i++ {
		s.tool(coder, "edit_file", 235+float64(i)*20, 250+float64(i)*20, false)
	}
	s.chat(coder, "claude-sonnet-4-6", "anthropic", "", 300, 380, k(30000), k(2500), k(26000))
	s.tool(coder, "run_tests", 390, 500, false)

	tester := s.agent(orch, "tester", "tester", hostSFF, 530, 640, testerFails)
	s.chat(tester, modelSmal, "vllm", epVLLM, 535, 580, k(8000), k(400), 0)
	s.tool(tester, "run_tests", 585, 635, testerFails)
	off := 0.0
	if testerFails {
		fix := s.agent(orch, "coder", "coder", hostDesk, 645, 760, false)
		s.chat(fix, "claude-sonnet-4-6", "anthropic", "", 650, 720, k(28000), k(1800), k(24000))
		s.tool(fix, "edit_file", 725, 740, false)
		retry := s.agent(orch, "tester", "tester", hostSFF, 765, 850, false)
		s.chat(retry, modelSmal, "vllm", epVLLM, 770, 800, k(8000), k(380), 0)
		s.tool(retry, "run_tests", 805, 845, false)
		off = 210
	}

	reviewer := s.agent(orch, "reviewer", "reviewer", hostDesk, 650+off, 720+off, false)
	s.chat(reviewer, "claude-opus-4-7", "anthropic", "", 655+off, 715+off, k(16000), k(1200), k(12000))
	s.chat(orch, "claude-sonnet-4-6", "anthropic", "", 725+off, 745+off, k(12000), k(600), k(9000))
	o.traces = append(o.traces, s.t.td)
	return s.at(end)
}

// workflow is a release train whose review gate is waiting and whose
// notes stage is still running: an awaiting-gate stall and an open turn.
func workflow(o *out) {
	const wf = "wf-release-0001"
	session := uuidish(2, 1)
	t := newTrace("demo-swarm", swarmRes, "gen_ai.conversation.id", session, "swarmwatch.workflow.run_id", wf)
	var zero pcommon.SpanID
	stage := func(id, kind, status, deps string) []any {
		a := []any{"swarmwatch.workflow.stage_id", id, "swarmwatch.workflow.stage_kind", kind, "swarmwatch.workflow.stage_status", status}
		if deps != "" {
			a = append(a, "swarmwatch.workflow.depends_on", deps)
		}
		return a
	}
	b0, b1 := ago(31*time.Minute), ago(24*time.Minute)
	build := t.span(zero, "invoke_agent builder", b0, b1, false, append([]any{"gen_ai.operation.name", "invoke_agent",
		"gen_ai.agent.name", "builder", "gen_ai.agent.id", "builder-wf1", "swarmwatch.host.id", hostDesk}, stage("build", "agent", "succeeded", "")...)...)
	t.span(build, "chat "+modelLoc, b0.Add(20*time.Second), b0.Add(3*time.Minute), false, "gen_ai.operation.name", "chat",
		"gen_ai.provider.name", "llama.cpp", "gen_ai.request.model", modelLoc, "gen_ai.usage.input_tokens", 9000,
		"gen_ai.usage.output_tokens", 1100, "swarmwatch.inference.endpoint", epLlama, "swarmwatch.workflow.stage_id", "build")
	markBusy(hostDesk, b0, b1)
	o.traces = append(o.traces, t.td)

	l := newLogs("demo-swarm", swarmRes...)
	common := []any{"gen_ai.conversation.id", session, "swarmwatch.workflow.run_id", wf}
	// The workflow run itself (no stage id): the parent of every stage.
	l.event("swarmwatch.workflow.status", ago(31*time.Minute), append([]any{"swarmwatch.workflow.status", "running"}, common...)...)
	l.event("swarmwatch.workflow.status", ago(14*time.Minute), append([]any{"swarmwatch.workflow.status", "awaiting_gate"}, common...)...)
	l.event("swarmwatch.workflow.stage", ago(24*time.Minute), append(common, stage("build", "agent", "succeeded", "")...)...)
	l.event("swarmwatch.workflow.stage", ago(14*time.Minute), append(append([]any{"swarmwatch.proposal.id", "prop-0001"}, common...),
		stage("review", "gate", "awaiting_approval", "build")...)...)
	// The notes stage: triggered and claimed, output started, not done.
	turn := append([]any{"swarmwatch.turn.id", "turn-notes-0001", "gen_ai.agent.id", "scribe-wf1", "gen_ai.agent.name", "scribe",
		"swarmwatch.host.id", hostSFF}, append(common, stage("notes", "agent", "running", "build")...)...)
	l.event("swarmwatch.turn.triggered", ago(4*time.Minute), append([]any{"swarmwatch.turn.trigger_kind", "stage"}, turn...)...)
	l.event("swarmwatch.turn.claimed", ago(4*time.Minute-3*time.Second), turn...)
	l.event("swarmwatch.turn.first_output", ago(90*time.Second), turn...)
	o.logs = append(o.logs, l.ld)
	markBusy(hostSFF, ago(4*time.Minute), anchor)
}

// --- Claude Code sessions ---------------------------------------------------

var ccRes = []any{"service.name", "claude-code", "service.version", "2.1.312", "os.type", "darwin", "host.arch", "arm64",
	"host.name", "demo-laptop"}

const ccUser = "de40de40de40de40de40de40de40de40de40de40de40de40de40de40de40de40"

func claudeSession(o *out, n int, t0 time.Time, interactions int) {
	session := uuidish(3, n)
	t := newTrace("com.anthropic.claude_code.tracing", ccRes, "session.id", session, "user.id", ccUser,
		"gen_ai.conversation.id", session, "gen_ai.provider.name", "anthropic")
	var zero pcommon.SpanID
	at := t0
	for i := 1; i <= interactions; i++ {
		dur := time.Duration(40+rng.IntN(200)) * time.Second
		model := "claude-sonnet-4-6"
		if i%3 == 0 {
			model = "claude-haiku-4-5"
		}
		inter := t.span(zero, "claude_code.interaction", at, at.Add(dur), false, "span.type", "interaction",
			"gen_ai.operation.name", "invoke_agent", "interaction.sequence", fmt.Sprint(i), "parent.source", "none")
		calls := 1 + rng.IntN(3)
		step := dur / time.Duration(calls+1)
		for c := 0; c < calls; c++ {
			s := at.Add(time.Duration(c)*step + 2*time.Second)
			e := s.Add(step * 2 / 3)
			req := fmt.Sprintf("req_demo%04d%02d%02d", n, i, c)
			t.span(inter, "claude_code.llm_request", s, e, false, "span.type", "llm_request", "model", model,
				"gen_ai.system", "anthropic", "gen_ai.request.model", model, "llm_request.context", "interaction",
				"input_tokens", fmt.Sprint(2+rng.IntN(40)), "output_tokens", fmt.Sprint(300+rng.IntN(2500)),
				"cache_read_tokens", fmt.Sprint(20000+rng.IntN(60000)), "cache_creation_tokens", fmt.Sprint(1000+rng.IntN(8000)),
				"request_id", req, "gen_ai.response.id", req, "ttft_ms", fmt.Sprint(600+rng.IntN(1500)),
				"duration_ms", fmt.Sprint(e.Sub(s).Milliseconds()), "success", true, "stop_reason", "end_turn", "attempt", "1")
			if c < calls-1 {
				tool := []string{"Read", "Edit", "Bash", "Grep"}[rng.IntN(4)]
				t.span(inter, "claude_code.tool", e, e.Add(step/4), false, "span.type", "tool", "gen_ai.operation.name", "execute_tool",
					"gen_ai.tool.name", tool, "tool_name", tool)
			}
		}
		at = at.Add(dur + time.Duration(30+rng.IntN(120))*time.Second)
	}
	o.traces = append(o.traces, t.td)
}

// --- Metrics ---------------------------------------------------------------

type series struct {
	md pmetric.Metrics
	ms pmetric.MetricSlice
	by map[string]pmetric.Metric
}

func newSeries(res ...any) *series {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	put(rm.Resource().Attributes(), res...)
	sm := rm.ScopeMetrics().AppendEmpty()
	sm.Scope().SetName("demo")
	return &series{md: md, ms: sm.Metrics(), by: map[string]pmetric.Metric{}}
}

func (s *series) gauge(name string, at time.Time, v float64, labels ...any) {
	m, ok := s.by[name]
	if !ok {
		m = s.ms.AppendEmpty()
		m.SetName(name)
		m.SetEmptyGauge()
		s.by[name] = m
	}
	dp := m.Gauge().DataPoints().AppendEmpty()
	dp.SetTimestamp(ts(at))
	dp.SetDoubleValue(round(v))
	put(dp.Attributes(), labels...)
}

func (s *series) counter(name string, start, at time.Time, v float64, labels ...any) {
	m, ok := s.by[name]
	if !ok {
		m = s.ms.AppendEmpty()
		m.SetName(name)
		sum := m.SetEmptySum()
		sum.SetIsMonotonic(true)
		sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		s.by[name] = m
	}
	dp := m.Sum().DataPoints().AppendEmpty()
	dp.SetStartTimestamp(ts(start))
	dp.SetTimestamp(ts(at))
	dp.SetDoubleValue(round(v))
	put(dp.Attributes(), labels...)
}

func round(v float64) float64 { return math.Round(v*1000) / 1000 }

func busyAt(host string, t time.Time) bool {
	for _, w := range busy[host] {
		if !t.Before(w[0]) && t.Before(w[1]) {
			return true
		}
	}
	return false
}

// endpoints writes an hour of llama.cpp and vLLM readings every 30 s.
func endpoints(o *out) {
	start := ago(62 * time.Minute)
	ll := newSeries("service.name", "llamacpp")
	vl := newSeries("service.name", "vllm")
	lab := func(ep string) []any { return []any{"endpoint", ep} }
	var lPrompt, lPromptS, lGen, lGenS, lCached float64
	var vPrompt, vGen, vQ, vH float64
	steps := int(62 * time.Minute / (30 * time.Second))
	for i := 0; i <= steps; i++ {
		at := start.Add(time.Duration(i) * 30 * time.Second)
		f := float64(i) / float64(steps) // 0 → 1 over the hour
		// llama.cpp: four slots, busy while the desk host works.
		busyL := 1.0
		if busyAt(hostDesk, at) {
			busyL = 3 + float64(rng.IntN(2))
		}
		deferred := 0.0
		if busyL >= 4 {
			deferred = float64(rng.IntN(2))
		}
		lPrompt += busyL * (900 + 300*rng.Float64())
		lPromptS += busyL * 0.9
		lGen += busyL * (110 + 40*rng.Float64())
		lGenS += busyL * 3.2
		lCached += busyL * (500 + 200*rng.Float64())
		ll.gauge("up", at, 1, lab(epLlama)...)
		ll.gauge("llamacpp:slots_total", at, 4, lab(epLlama)...)
		ll.gauge("llamacpp:slots_busy", at, busyL, lab(epLlama)...)
		ll.gauge("llamacpp:requests_processing", at, busyL, lab(epLlama)...)
		ll.gauge("llamacpp:requests_deferred", at, deferred, lab(epLlama)...)
		ll.gauge("llamacpp:context_pressure", at, 0.35+0.3*f+0.05*rng.Float64(), lab(epLlama)...)
		ll.counter("llamacpp:prompt_tokens_total", start, at, lPrompt, lab(epLlama)...)
		ll.counter("llamacpp:prompt_seconds_total", start, at, lPromptS, lab(epLlama)...)
		ll.counter("llamacpp:tokens_predicted_total", start, at, lGen, lab(epLlama)...)
		ll.counter("llamacpp:tokens_predicted_seconds_total", start, at, lGenS, lab(epLlama)...)
		ll.counter("llamacpp:prompt_tokens_cached_total", start, at, lCached, lab(epLlama)...)

		// vLLM: KV cache climbing to 96 %, a queue forming at the end.
		running := 1.0 + float64(rng.IntN(2))
		if busyAt(hostSFF, at) {
			running += 3
		}
		waiting := 0.0
		kv := 0.42 + 0.5*f + 0.03*rng.Float64()
		if f > 0.88 {
			kv = 0.955 + 0.01*rng.Float64()
			waiting = 1 + float64(rng.IntN(3))
		}
		vPrompt += running * (1500 + 400*rng.Float64())
		vGen += running * (420 + 80*rng.Float64())
		q := running * 4
		vQ += q
		vH += q * (0.7 - 0.2*f)
		vl.gauge("up", at, 1, lab(epVLLM)...)
		vl.gauge("vllm:num_requests_running", at, running, lab(epVLLM)...)
		vl.gauge("vllm:num_requests_waiting", at, waiting, lab(epVLLM)...)
		vl.gauge("vllm:kv_cache_usage_perc", at, kv, lab(epVLLM)...)
		vl.counter("vllm:prompt_tokens_total", start, at, vPrompt, lab(epVLLM)...)
		vl.counter("vllm:generation_tokens_total", start, at, vGen, lab(epVLLM)...)
		vl.counter("vllm:prefix_cache_queries_total", start, at, vQ, lab(epVLLM)...)
		vl.counter("vllm:prefix_cache_hits_total", start, at, vH, lab(epVLLM)...)
	}
	o.metrics = append(o.metrics, ll.md, vl.md)
}

// power writes both hosts' power every 2 minutes for the last 26 hours.
func power(o *out) {
	p := newSeries("service.name", "power-exporter")
	start := ago(26 * time.Hour)
	for at := start; !at.After(anchor); at = at.Add(2 * time.Minute) {
		desk := 70 + 15*rng.Float64()
		if busyAt(hostDesk, at) {
			desk = 290 + 40*rng.Float64()
		}
		sff := 28 + 4*rng.Float64()
		if busyAt(hostSFF, at) {
			sff = 70 + 12*rng.Float64()
		}
		p.gauge("gpu_power_watts", at, desk, "host", hostDesk)
		p.gauge("node_power_watts", at, sff, "host", hostSFF)
	}
	o.metrics = append(o.metrics, p.md)
}

// --- Cost config, extras, calibration --------------------------------------

const costConfig = `{
  "plans": [
    {"id": "claude-max", "provider": "anthropic", "name": "Claude Max (demo)", "price_usd": 100,
     "windows": [{"name": "five_hour", "unit": "percent"}, {"name": "seven_day", "unit": "percent"}]}
  ],
  "accounts": [
    {"key": "demo-max", "kind": "subscription-plan", "provider": "anthropic", "label": "Claude Max (demo)", "plan": "claude-max",
     "match": {"runtimes": ["claude-code"]}},
    {"key": "demo-api", "kind": "metered-api", "provider": "anthropic", "label": "Team API (demo)",
     "match": {"runtimes": ["demo-swarm"], "providers": ["anthropic"]}},
    {"key": "demo-lab", "kind": "local-compute", "label": "Home lab (demo)"}
  ],
  "tariffs": {"home": {"usd_per_kwh": 0.21, "solar_share": 0.35, "solar_usd_per_kwh": 0.04}},
  "hosts": [
    {"name": "desk-gpu", "tariff": "home", "power": [{"name": "gpu_power_watts", "labels": {"host": "desk-gpu"}}],
     "base_watts": 45, "psu_efficiency": 0.9, "endpoints": ["llama-desk"], "account": "demo-lab"},
    {"name": "sff-node", "tariff": "home", "wall_meter": {"name": "node_power_watts", "labels": {"host": "sff-node"}},
     "endpoints": ["vllm-sff"], "account": "demo-lab"}
  ],
  "cost_centers": [{"name": "release-team", "accounts": ["demo-api", "demo-max", "demo-lab"]}]
}
`

func extras(claudeSessions []string) demo.Extras {
	x := demo.Extras{Anchor: anchor, PlanAccount: "Claude Max (demo)", Hosts: []string{hostDesk, hostSFF}}
	// Five-hour window: opened 4h40m ago, now at 81 %, resets in 20 min.
	fiveReset := anchor.Add(20 * time.Minute)
	sevenReset := anchor.Add(3*24*time.Hour + 5*time.Hour)
	pts := []struct {
		ago  time.Duration
		five float64
	}{{280, 0.12}, {230, 0.26}, {170, 0.41}, {120, 0.55}, {75, 0.66}, {35, 0.74}, {5, 0.81}}
	for i, p := range pts {
		at := ago(p.ago * time.Minute)
		sess := claudeSessions[len(claudeSessions)-1-i%3]
		x.PlanSamples = append(x.PlanSamples,
			store.PlanSample{Time: at, Source: "statusline", Runtime: "claude-code", SessionID: sess, Window: "five_hour", UsedRatio: p.five, ResetsAt: fiveReset},
			store.PlanSample{Time: at, Source: "statusline", Runtime: "claude-code", SessionID: sess, Window: "seven_day", UsedRatio: 0.335 + 0.005*float64(i)/6, ResetsAt: sevenReset})
	}
	// A resolved alert from yesterday: the tester's error rate.
	labels := map[string]string{"agent": "tester (demo-swarm)"}
	fired, resolved := ago(26*time.Hour), ago(25*time.Hour)
	x.Alerts = []store.Alert{{ID: "demo-alert-0001", Rule: "agent-error-rate", Severity: "warning", Labels: labels,
		State: store.AlertResolved, Value: 0.33, Threshold: 0.25, Summary: "tester (demo-swarm): 33% of turns ended in error over 1h",
		Since: fired.Add(-2 * time.Minute), FiredAt: fired, Resolved: resolved, LastEval: resolved}}
	for _, tr := range []struct {
		st store.AlertState
		at time.Time
	}{{store.AlertPending, fired.Add(-2 * time.Minute)}, {store.AlertFiring, fired}, {store.AlertResolved, resolved}} {
		x.AlertHistory = append(x.AlertHistory, store.AlertTransition{AlertID: "demo-alert-0001", Rule: "agent-error-rate",
			Severity: "warning", Labels: labels, State: tr.st, Value: 0.33, Summary: x.Alerts[0].Summary, At: tr.at})
	}
	return x
}

// calibration writes offline items: the coder is overconfident, the
// reviewer well calibrated, the tester underconfident.
func calibration() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	type item struct {
		ItemID        string    `json:"item_id"`
		Agent         string    `json:"agent"`
		Model         string    `json:"model"`
		TaskType      string    `json:"task_type"`
		Confidence    float64   `json:"confidence"`
		EstimateS     float64   `json:"estimate_seconds"`
		ActualS       float64   `json:"actual_seconds"`
		Success       bool      `json:"success"`
		JudgeModel    string    `json:"judge_model"`
		PromptVersion string    `json:"judge_prompt_version"`
		Time          time.Time `json:"time"`
	}
	agents := []struct {
		name, model, task string
		bias              float64 // observed success minus stated confidence
	}{{"coder", "claude-sonnet-4-6", "refactor", -0.25}, {"reviewer", "claude-opus-4-7", "review", 0}, {"tester", modelSmal, "test-plan", 0.15}}
	n := 0
	for _, a := range agents {
		for i := 0; i < 24; i++ {
			n++
			conf := 0.3 + 0.65*rng.Float64()
			conf = math.Round(conf*20) / 20
			p := math.Max(0.02, math.Min(0.98, conf+a.bias))
			est := 60 + 240*rng.Float64()
			_ = enc.Encode(item{ItemID: fmt.Sprintf("demo-item-%03d", n), Agent: a.name, Model: a.model, TaskType: a.task,
				Confidence: conf, EstimateS: math.Round(est), ActualS: math.Round(est * (0.7 + 0.9*rng.Float64())),
				Success: rng.Float64() < p, JudgeModel: "judge-model-a", PromptVersion: "v1",
				Time: ago(time.Duration(14*24-i*13) * time.Hour)})
		}
	}
	return b.Bytes()
}

// --- Main ---------------------------------------------------------------------

func telemetry() ([]byte, []string) {
	o := &out{}
	// The release swarm: twice a day for six days, then four more in the
	// last day. The tester fails a few runs (and passes on a retry).
	n := 0
	fails := map[int]bool{3: true, 8: true, 12: true, 13: true, 14: true}
	for day := 6; day >= 1; day-- {
		for _, hour := range []time.Duration{9, 17} {
			n++
			swarmRun(o, n, ago(time.Duration(day)*24*time.Hour-hour*time.Hour+12*time.Hour), fails[n])
		}
	}
	for _, back := range []time.Duration{6 * time.Hour, 75 * time.Minute, 15 * time.Minute} {
		n++
		swarmRun(o, n, ago(back), fails[n])
	}
	workflow(o)
	var sessions []string
	for i, back := range []time.Duration{150, 128, 101, 77, 54, 30, 22, 9, 5, 1} {
		claudeSession(o, i+1, ago(back*time.Hour+time.Duration(rng.IntN(50))*time.Minute), 2+rng.IntN(3))
		sessions = append(sessions, uuidish(3, i+1))
	}
	claudeSession(o, 11, ago(50*time.Minute), 3)
	sessions = append(sessions, uuidish(3, 11))
	endpoints(o)
	gateway(o)
	power(o)

	var buf bytes.Buffer
	rec := ingest.NewRecorder(&buf)
	ctx := context.Background()
	for _, td := range o.traces {
		must(rec.ConsumeTraces(ctx, td))
	}
	for _, ld := range o.logs {
		must(rec.ConsumeLogs(ctx, ld))
	}
	for _, md := range o.metrics {
		must(rec.ConsumeMetrics(ctx, md))
	}
	return buf.Bytes(), sessions
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "demodata:", err)
		os.Exit(1)
	}
}

func main() {
	dir := flag.String("o", "internal/demo/data", "output directory")
	check := flag.Bool("check", false, "compare with the files in -o instead of writing them")
	flag.Parse()
	tel, sessions := telemetry()
	x, err := json.MarshalIndent(extras(sessions), "", "  ")
	must(err)
	files := map[string][]byte{
		demo.TelemetryFile:   tel,
		demo.CostFile:        []byte(costConfig),
		demo.ExtrasFile:      append(x, '\n'),
		demo.CalibrationFile: calibration(),
	}
	stale := false
	for _, name := range []string{demo.TelemetryFile, demo.CostFile, demo.ExtrasFile, demo.CalibrationFile} {
		p := filepath.Join(*dir, name)
		if *check {
			old, err := os.ReadFile(p)
			if err != nil || !bytes.Equal(old, files[name]) {
				fmt.Fprintf(os.Stderr, "demodata: %s is out of date: run go run ./tools/demodata\n", p)
				stale = true
			}
			continue
		}
		must(os.WriteFile(p, files[name], 0o644))
		fmt.Printf("wrote %s (%d bytes)\n", p, len(files[name]))
	}
	if stale {
		os.Exit(1)
	}
}
