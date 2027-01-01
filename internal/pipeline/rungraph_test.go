package pipeline_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

var base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func sec(s float64) time.Time { return base.Add(time.Duration(s * float64(time.Second))) }

func write(t *testing.T, p *pipeline.Pipeline, b model.Batch) {
	t.Helper()
	if err := p.Write(context.Background(), b); err != nil {
		t.Fatal(err)
	}
}

func runOf(t *testing.T, st *sqlite.Store, runtime, session, agent string) model.Run {
	t.Helper()
	runs, err := st.ListRuns(context.Background(), store.RunFilter{Runtime: runtime, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.SessionID == session && (agent == "" || r.AgentName == agent || r.AgentID == agent) {
			return r.Run
		}
	}
	t.Fatalf("no run %s/%s/%s in %+v", runtime, session, agent, runs)
	return model.Run{}
}

func roots(t *testing.T, st *sqlite.Store) []store.RunSummary {
	t.Helper()
	rs, err := st.ListRuns(context.Background(), store.RunFilter{RootsOnly: true, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// reSession moves a fixture into another session and stamps extra
// attributes on every record (as OTEL_RESOURCE_ATTRIBUTES would).
func reSession(b model.Batch, session string, attrs map[string]string) model.Batch {
	var out model.Batch
	for _, s := range b.Spans {
		s.SessionID = session
		s.TraceID = session + s.TraceID[len(session):]
		s.Attributes = withAttrs(s.Attributes, attrs)
		out.Spans = append(out.Spans, s)
	}
	for _, e := range b.Events {
		e.SessionID = session
		if e.TraceID != "" {
			e.TraceID = session + e.TraceID[len(session):]
		}
		e.Attributes = withAttrs(e.Attributes, attrs)
		out.Events = append(out.Events, e)
	}
	return out
}

func withAttrs(a, extra map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// `swarmwatch wrap` inside another wrapped agent: the child Claude Code
// session (with its two subagents) hangs under the launcher's run, even
// when the child's data arrives first, and stays there when the child
// session is reassembled.
func TestCrossSessionWrap(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	child := reSession(testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents), "child",
		map[string]string{rungraph.AttrRunID: "wrap_child", rungraph.AttrRunParentID: "wrap_parent"})
	write(t, p, model.Batch{Spans: child.Spans[:5]})
	write(t, p, model.Batch{Spans: child.Spans[5:], Events: child.Events})
	if n := len(roots(t, st)); n != 1 {
		t.Fatalf("before the parent arrives: %d roots", n)
	}
	parent := model.Span{TraceID: "pt", SpanID: "p1", Name: "invoke_agent", Kind: model.KindInvokeAgent, Runtime: "aider",
		SessionID: "parent", Start: sec(0), End: sec(3600), Attributes: map[string]string{rungraph.AttrRunID: "wrap_parent"}}
	write(t, p, model.Batch{Spans: []model.Span{parent}})

	check := func(stage string) {
		t.Helper()
		rs := roots(t, st)
		if len(rs) != 1 || rs[0].SessionID != "parent" || rs[0].Descendants != 3 {
			t.Fatalf("%s: roots %+v", stage, rs)
		}
		tree, err := st.Tree(ctx, rs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		cm := runOf(t, st, model.RuntimeClaudeCode, "child", "main")
		var cross *model.Edge
		for i, e := range tree.Edges {
			if e.To == cm.ID {
				cross = &tree.Edges[i]
			}
		}
		if len(tree.Runs) != 4 || cross == nil || cross.From != rs[0].ID || cross.Kind != model.EdgeSpawn || cross.Evidence != model.EvidenceExplicit {
			t.Fatalf("%s: tree %d runs, cross edge %+v", stage, len(tree.Runs), cross)
		}
		if cm.ParentID != rs[0].ID || cm.RootID != rs[0].ID {
			t.Errorf("%s: child main %+v", stage, cm)
		}
	}
	check("after parent")
	// A late record in the child session reassembles it.
	late := child.Events[len(child.Events)-1]
	late.Time = late.Time.Add(time.Second)
	late.Attributes = withAttrs(late.Attributes, map[string]string{"event.sequence": "999"})
	write(t, p, model.Batch{Events: []model.Event{late}})
	check("after child reassembly")
	// And reassembling the parent changes nothing.
	parent2 := parent
	parent2.SpanID = "p2"
	write(t, p, model.Batch{Spans: []model.Span{parent2}})
	check("after parent reassembly")
}

// TRACEPARENT propagated into a child CLI: the child's root span parents to
// a span of the launching session: an exact (trace) spawn edge.
func TestCrossSessionTraceparent(t *testing.T) {
	p, st := newPipeline(t)
	sp := func(session, id, parent string, kind model.Kind, start, end float64) model.Span {
		return model.Span{TraceID: "T", SpanID: id, ParentSpanID: parent, Name: string(kind), Kind: kind, Runtime: "rt",
			SessionID: session, Start: sec(start), End: sec(end)}
	}
	// Child first (late parent).
	write(t, p, model.Batch{Spans: []model.Span{sp("child", "c1", "tool1", model.KindInvokeAgent, 2, 8)}})
	write(t, p, model.Batch{Spans: []model.Span{
		sp("outer", "o1", "", model.KindInvokeAgent, 0, 10),
		sp("outer", "tool1", "o1", model.KindExecuteTool, 1, 9),
	}})
	rs := roots(t, st)
	if len(rs) != 1 || rs[0].SessionID != "outer" || rs[0].Descendants != 1 {
		t.Fatalf("roots %+v", rs)
	}
	tree, _ := st.Tree(context.Background(), rs[0].ID)
	if len(tree.Edges) != 1 || tree.Edges[0].Evidence != model.EvidenceTrace || tree.Edges[0].Kind != model.EdgeSpawn {
		t.Fatalf("edges %+v", tree.Edges)
	}
}

// ligus builds a record in the shape the Ligus exporter (WS5) emits for the
// run graph: lifecycle events and workflow stage events.
func ligus(name string, at time.Time, agent string, attrs map[string]string) model.Event {
	return model.Event{Name: name, Runtime: model.RuntimeLigus, SessionID: "chat-1", AgentID: agent, Time: at, Attributes: attrs}
}

func stage(at time.Time, id, kind, deps, status string, extra map[string]string) model.Event {
	a := map[string]string{rungraph.AttrWorkflowRunID: "wf-1", rungraph.AttrStageID: id, rungraph.AttrStageKind: kind,
		rungraph.AttrStageDependsOn: deps, rungraph.AttrStageStatus: status}
	for k, v := range extra {
		a[k] = v
	}
	return ligus(rungraph.EventStageStatus, at, "", a)
}

// Phase-1 acceptance 2, run-graph part (the Ligus dashboard parity half is
// WS5's): workflow agent → gate → agent yields stage runs under the
// workflow run, a gate edge, and a stall "awaiting gate" once the gate has
// waited past the policy — evaluated on the ticker, with no new data.
func TestAcceptance2_WorkflowGateStall(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	now := sec(0)
	p.Now = func() time.Time { return now }
	gate := map[string]string{rungraph.AttrProposalID: "prop-1"}
	write(t, p, model.Batch{Events: []model.Event{
		ligus(rungraph.EventStageStatus, sec(0.5), "", map[string]string{rungraph.AttrWorkflowRunID: "wf-1", rungraph.AttrWorkflowStatus: "running"}),
		stage(sec(0.5), "draft", "agent", "", "running", nil),
		stage(sec(0.5), "review", "gate", "draft", "pending", nil),
		stage(sec(0.5), "ship", "agent", "review", "pending", nil),
		stage(sec(10.1), "draft", "agent", "", "succeeded", nil),
		stage(sec(10.1), "review", "gate", "draft", "awaitingApproval", gate),
		ligus(rungraph.EventStageStatus, sec(10.1), "", map[string]string{rungraph.AttrWorkflowRunID: "wf-1", rungraph.AttrWorkflowStatus: "awaiting_gate"}),
	}})
	wf := runOf(t, st, model.RuntimeLigus, "chat-1", "workflow")
	tree, err := st.Tree(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Runs) != 4 || tree.RootID != wf.ID {
		t.Fatalf("tree %+v", tree)
	}
	kinds := map[string]int{}
	for _, e := range tree.Edges {
		kinds[string(e.Kind)]++
	}
	// wf→draft, wf→review, wf→ship (stage); draft→review (stage); review→ship (gate)
	if kinds["stage"] != 4 || kinds["gate"] != 1 {
		t.Fatalf("edge kinds %v: %+v", kinds, tree.Edges)
	}

	stalls := func() []model.Stall {
		t.Helper()
		if err := p.EvaluateStalls(ctx); err != nil {
			t.Fatal(err)
		}
		ss, err := st.Stalls(ctx, store.StallFilter{})
		if err != nil {
			t.Fatal(err)
		}
		return ss
	}
	now = sec(60)
	if ss := stalls(); len(ss) != 0 {
		t.Fatalf("stalled before the policy timeout: %+v", ss)
	}
	now = sec(10.1 + 6*60)
	ss := stalls()
	review := runOf(t, st, model.RuntimeLigus, "chat-1", "stage:review")
	got := map[string]model.Stall{}
	for _, s := range ss {
		got[s.RunID] = s
	}
	if v, ok := got[review.ID]; !ok || v.Reason != model.StallAwaitingGate || v.GateID != "prop-1" || v.RootID != wf.ID {
		t.Fatalf("review stall %+v (all %+v)", v, ss)
	}
	if v := got[wf.ID]; v.Reason != model.StallAwaitingGate {
		t.Errorf("workflow should be stalled on its gate: %+v", v)
	}
	if len(ss) != 2 {
		t.Errorf("stalls %+v: the pending ship stage is not stalled itself", ss)
	}
	if r, _ := st.GetRun(ctx, review.ID); r.Status != model.RunStalled {
		t.Errorf("review status %s", r.Status)
	}

	// Approved: the gate resolves, ship runs, the stall clears; the gate
	// edge carries the time the gate held ship up.
	now = sec(400)
	write(t, p, model.Batch{Events: []model.Event{
		stage(sec(365), "review", "gate", "draft", "succeeded", gate),
		stage(sec(366), "ship", "agent", "review", "running", nil),
	}})
	if ss := stalls(); len(ss) != 0 {
		t.Fatalf("stalls after approval: %+v", ss)
	}
	tree, _ = st.Tree(ctx, wf.ID)
	for _, e := range tree.Edges {
		if e.Kind == model.EdgeGate && e.WaitMS != 355_900 {
			t.Errorf("gate edge wait %d ms, want 355900 (gate opened 10.1s, ship started 366s)", e.WaitMS)
		}
	}
	if r, _ := st.GetRun(ctx, review.ID); r.Status != model.RunDone {
		t.Errorf("review status after approval %s", r.Status)
	}
}

// Hand-off between agents of one chat: the reviewer answers the drafter's
// message. The edge is explicit, carries the hand-off wait, and the
// reviewer's run hangs under the drafter's.
func TestHandoffWait(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	turn := func(name string, at float64, agent, id string, attrs map[string]string) model.Event {
		return ligus(name, sec(at), agent, withAttrs(attrs, map[string]string{rungraph.AttrTurnID: id}))
	}
	write(t, p, model.Batch{Events: []model.Event{
		turn(rungraph.EventTurnTriggered, 0, "drafter", "m-2", map[string]string{rungraph.AttrTurnTriggerID: "m-1", rungraph.AttrTurnTriggerKind: "user"}),
		turn(rungraph.EventTurnClaimed, 1, "drafter", "m-2", nil),
		turn(rungraph.EventTurnCompleted, 9, "drafter", "m-2", map[string]string{rungraph.AttrTurnOutputID: "m-2", rungraph.AttrTurnOutputLen: "120"}),
		turn(rungraph.EventTurnTriggered, 9, "reviewer", "m-3", map[string]string{rungraph.AttrTurnTriggerID: "m-2", rungraph.AttrTurnTriggerKind: "agent"}),
		turn(rungraph.EventTurnClaimed, 15, "reviewer", "m-3", nil),
		turn(rungraph.EventTurnCompleted, 20, "reviewer", "m-3", map[string]string{rungraph.AttrTurnOutputLen: "40"}),
	}})
	drafter := runOf(t, st, model.RuntimeLigus, "chat-1", "drafter")
	reviewer := runOf(t, st, model.RuntimeLigus, "chat-1", "reviewer")
	if reviewer.ParentID != drafter.ID || reviewer.RootID != drafter.RootID {
		t.Fatalf("reviewer %+v under drafter %+v", reviewer, drafter)
	}
	tree, _ := st.Tree(ctx, drafter.ID)
	var h *model.Edge
	for i, e := range tree.Edges {
		if e.Kind == model.EdgeHandoff {
			h = &tree.Edges[i]
		}
		if e.Kind == model.EdgeSpawn && e.To == reviewer.ID {
			t.Errorf("unexpected spawn edge into the reviewer: %+v", e)
		}
	}
	if h == nil || h.From != drafter.ID || h.WaitMS != 6000 || h.Evidence != model.EvidenceExplicit {
		t.Fatalf("handoff edge %+v", h)
	}
	turns, err := st.Turns(ctx, store.TurnFilter{RunID: reviewer.ID})
	if err != nil || len(turns) != 1 || ms(turns[0].QueueMS) != 6000 || turns[0].TriggerKind != model.TriggerAgent {
		t.Fatalf("reviewer turns %+v, %v", turns, err)
	}
}

func ms(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}

// Acceptance 3 end to end: the abandoned verdict lands on the stored turn,
// survives a reassembly of its session, and a late completion overrides it.
func TestAcceptance3_AbandonedThroughStore(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	now := sec(0)
	p.Now = func() time.Time { return now }
	turn := func(name string, at float64, attrs map[string]string) model.Event {
		return ligus(name, sec(at), "shipper", withAttrs(attrs, map[string]string{rungraph.AttrTurnID: "m-9"}))
	}
	host := func(name string, at float64) model.Event {
		return model.Event{Name: name, Runtime: model.RuntimeLigus, Time: sec(at), Attributes: map[string]string{rungraph.AttrHostID: "worker-1"}}
	}
	write(t, p, model.Batch{Events: []model.Event{
		host(rungraph.EventHostHeartbeat, 0),
		turn(rungraph.EventTurnTriggered, 1, nil),
		turn(rungraph.EventTurnClaimed, 2, map[string]string{rungraph.AttrHostID: "worker-1"}),
		turn(rungraph.EventTurnFirstOutput, 3, nil),
		host(rungraph.EventHostOffline, 4),
	}})
	now = sec(5)
	if err := p.EvaluateStalls(ctx); err != nil {
		t.Fatal(err)
	}
	outcome := func() model.Turn {
		ts, err := st.Turns(ctx, store.TurnFilter{AgentName: "shipper"})
		if err != nil || len(ts) != 1 {
			t.Fatalf("turns %+v %v", ts, err)
		}
		return ts[0]
	}
	if tr := outcome(); tr.Outcome != model.OutcomeAbandoned || !tr.Open {
		t.Fatalf("after host death: %+v", tr)
	}
	run := runOf(t, st, model.RuntimeLigus, "chat-1", "shipper")
	if run.Status != model.RunStalled {
		t.Errorf("run status %s", run.Status)
	}
	write(t, p, model.Batch{Events: []model.Event{ligus("unrelated", sec(4.5), "", nil)}})
	if tr := outcome(); tr.Outcome != model.OutcomeAbandoned {
		t.Fatalf("verdict lost on reassembly: %+v", tr)
	}
	// The host comes back and the turn completes after all.
	write(t, p, model.Batch{Events: []model.Event{turn(rungraph.EventTurnCompleted, 30, map[string]string{rungraph.AttrTurnOutputLen: "12"}),
		host(rungraph.EventHostHeartbeat, 31)}})
	now = sec(32)
	if err := p.EvaluateStalls(ctx); err != nil {
		t.Fatal(err)
	}
	if tr := outcome(); tr.Outcome != model.OutcomeSuccess || tr.Open {
		t.Fatalf("late completion: %+v", tr)
	}
	if r, _ := st.GetRun(ctx, run.ID); r.Status != model.RunDone {
		t.Errorf("run status after completion %s", r.Status)
	}
}

// Phase-1 acceptance 5, run-graph part: a turn whose model call hit the
// llama.cpp endpoint while it had deferred requests shows (inferred) queue
// time — also when the scrape lands after the turn was assembled.
func TestAcceptance5_TurnQueueFromEndpoint(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	p.EndpointAliases = map[string]string{"10.0.0.5:8080": "gpu-desktop"}
	p.ScrapeStep = 15 * time.Second
	now := sec(120)
	p.Now = func() time.Time { return now }
	raw, err := os.ReadFile(testfixtures.Path("llamacpp", "metrics-spec-1slot.prom"))
	if err != nil {
		t.Fatal(err)
	}
	scrapeAt := func(at time.Time, deferred string) {
		t.Helper()
		body := strings.Replace(string(raw), "llamacpp:requests_deferred 0", "llamacpp:requests_deferred "+deferred, 1)
		pts, err := scrape.Parse(strings.NewReader(body), "llamacpp", "gpu-desktop", at)
		if err != nil {
			t.Fatal(err)
		}
		write(t, p, model.Batch{Metrics: pts})
	}
	turnSpans := func(session string, start float64) []model.Span {
		return []model.Span{
			{TraceID: session, SpanID: session + "-a", Name: "invoke_agent", Kind: model.KindInvokeAgent, Runtime: "aider", SessionID: session,
				Start: sec(start), End: sec(start + 10)},
			{TraceID: session, SpanID: session + "-c", ParentSpanID: session + "-a", Name: "chat", Kind: model.KindChat, Runtime: "aider", SessionID: session,
				Start: sec(start + 0.5), End: sec(start + 9),
				Attributes: map[string]string{"server.address": "10.0.0.5", "server.port": "8080", "ttft_ms": "4000"}},
		}
	}
	scrapeAt(sec(0), "0")
	scrapeAt(sec(15), "2") // two requests waiting for a slot
	scrapeAt(sec(18), "0")
	write(t, p, model.Batch{Spans: turnSpans("busy", 14)}) // call 14.5 → first token 18.5
	write(t, p, model.Batch{Spans: turnSpans("idle", 40)})
	queue := func(session string) (int64, model.Evidence) {
		ts, err := st.Turns(ctx, store.TurnFilter{Runtime: "aider"})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range ts {
			if x.SessionID == session {
				if x.Endpoint != "gpu-desktop" {
					t.Errorf("%s endpoint %q", session, x.Endpoint)
				}
				return ms(x.QueueMS), x.QueueEvidence
			}
		}
		t.Fatalf("no turn in %s", session)
		return 0, ""
	}
	if q, ev := queue("busy"); q != 3000 || ev != model.EvidenceInferred {
		t.Errorf("busy turn queue %d (%s), want 3000 inferred", q, ev)
	}
	if q, _ := queue("idle"); q != -1 {
		t.Errorf("idle turn queue %d, want none", q)
	}
	// The scrape showing the idle turn's wait arrives late; the evaluator's
	// tick picks it up.
	scrapeAt(sec(39), "1")
	scrapeAt(sec(42), "0")
	if err := p.EvaluateStalls(ctx); err != nil {
		t.Fatal(err)
	}
	if q, ev := queue("idle"); q != 1500 || ev != model.EvidenceInferred {
		t.Errorf("idle turn after late scrape %d (%s), want 1500", q, ev)
	}
}

// Debounced assembly: writes only mark sessions dirty; one flush per tick
// assembles each once; Run flushes on shutdown.
func TestDebouncedAssembly(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	p.Debounce = time.Hour // ticks never fire in this test
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	for i := range b.Spans {
		write(t, p, model.Batch{Spans: b.Spans[i : i+1]})
	}
	if p.Pending() != 1 || len(roots(t, st)) != 0 {
		t.Fatalf("pending %d, roots %d before flush", p.Pending(), len(roots(t, st)))
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if rs := roots(t, st); len(rs) != 1 || rs[0].Descendants != 2 || p.Pending() != 0 {
		t.Fatalf("after flush: %+v pending %d", rs, p.Pending())
	}
	write(t, p, model.Batch{Events: b.Events})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { p.Run(runCtx); close(done) }()
	cancel()
	<-done
	if p.Pending() != 0 {
		t.Fatal("Run did not flush on shutdown")
	}
	turns, err := st.Turns(ctx, store.TurnFilter{})
	if err != nil || len(turns) != 3 {
		t.Fatalf("turns %d, %v", len(turns), err)
	}
}

// Records outside any session (Codex api_request before the conversation
// starts) are stored but never assembled into a "<runtime>||main" run.
func TestEmptySessionNotAssembled(t *testing.T) {
	p, st := newPipeline(t)
	p.Debounce = time.Hour
	write(t, p, model.Batch{Events: []model.Event{
		{Name: "codex.api_request", Runtime: model.RuntimeCodex, Time: sec(1), Outcome: model.OutcomeSuccess},
	}})
	if p.Pending() != 0 {
		t.Errorf("pending %d, want 0", p.Pending())
	}
	p.Debounce = 0
	write(t, p, model.Batch{Events: []model.Event{
		{Name: "codex.api_request", Runtime: model.RuntimeCodex, Time: sec(2), Outcome: model.OutcomeSuccess},
		{Name: "codex.user_prompt", Runtime: model.RuntimeCodex, SessionID: "conv-1", Time: sec(3)},
	}})
	runs, err := st.ListRuns(context.Background(), store.RunFilter{Runtime: model.RuntimeCodex, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].SessionID != "conv-1" {
		t.Errorf("runs %+v, want only conv-1", runs)
	}
}

// Self-report and claim attributes on ingested records are captured into
// the calibration tables (claims.FromBatch + claims.Record).
func TestSelfReportAttributesCaptured(t *testing.T) {
	ctx := context.Background()
	p, st := newPipeline(t)
	write(t, p, model.Batch{Spans: []model.Span{{TraceID: "tr", SpanID: "turn1", Kind: model.KindInvokeAgent, Runtime: model.RuntimeClaudeCode,
		SessionID: "s1", AgentName: "coder", Start: sec(1), End: sec(5), Attributes: map[string]string{
			claims.AttrConfidence: "0.7", claims.AttrClaimKind: claims.KindClosedProposals, claims.AttrTargets: "P1,P2"}}}})
	cs, err := st.Claims(ctx, store.ClaimFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].SubjectID != "turn1" || len(cs[0].Targets) != 2 || cs[0].State != store.ClaimUnverifiable {
		t.Errorf("claims %+v", cs)
	}
	rows, err := st.Calibration(ctx, store.CalibrationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Errorf("self-reports %+v", rows)
	}
}
