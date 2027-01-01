// Package rungraph builds the run graph (DESIGN.md §5.2) from normalised
// spans and events.
//
// Assemble is a pure function over all records of one session: given the
// same records in any order it returns the same runs, edges, turns, link
// keys and run states. The pipeline re-runs it for the sessions a tick
// touched, which makes the assembler idempotent and tolerant of late or
// out-of-order data by construction (docs/adr/0003-run-graph-edge-evidence.md).
//
// Cross-session edges (TRACEPARENT / wrap children, hand-offs, workflow
// stages and gates) are a second pass over runs: Assemble emits link keys
// (model.RunLink) and Resolve matches them across sessions (links.go).
// Derived metrics per tree (depth, fan-out, critical path, self vs total
// cost) are in analyze.go; stall detection, evaluated on a ticker, in
// stall.go; the inferred turn ↔ endpoint queue join in endpoint.go.
package rungraph

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Result is the assembled graph for one session.
type Result struct {
	Runs  []model.Run
	Edges []model.Edge
	// SpanRun maps "traceID/spanID" to the owning run id.
	SpanRun map[string]string
	// EventRun maps an event's index in the input slice to its run id.
	EventRun map[int]string
	// Turns are the session's turns, ordered by run then sequence.
	Turns []model.Turn
	// Links are the cross-run keys this session provides and needs.
	Links []model.RunLink
	// States hold per-run state for the stall evaluator, one per run.
	States []model.RunState
}

// RunID derives a stable run id from a run key.
func RunID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "run_" + hex.EncodeToString(sum[:8])
}

// SessionKey identifies the assembly unit for a record.
func SessionKey(runtime, session string) string { return runtime + "|" + session }

type runAcc struct {
	run          model.Run
	key          string
	parentAgent  string // explicit parent agent id (runtime-stamped)
	firstSpan    *model.Span
	completed    bool
	sawTurnError bool
	models       map[string]bool
	turnSpans    map[string]bool // invoke_agent spans
	turnPrompts  map[string]bool // prompt ids from events (traces off)
	toolSpans    int
	toolEvents   int

	// Codex sub-agents (links.go, KeyCall): spawn tool calls this run made
	// (call id -> when the result was logged), and spawn spans recorded
	// in this run's session, which Codex puts in the child's trace.
	spawnCalls map[string]time.Time
	spawnedBy  map[string]time.Time

	// Cross-run keys and stall state (links.go, stall.go).
	ext          attrPick // swarmwatch.run.id
	extParent    attrPick // swarmwatch.run.parent_id
	wfRun        attrPick
	stageID      attrPick
	stageKind    attrPick
	dependsOn    attrPick
	proposalID   attrPick
	host         latestPick
	hostName     latestPick // display host: host.name, else the host id
	endpoint     latestPick
	stageStatus  latestPick
	wfStatus     latestPick
	stageStarted time.Time // first record with a non-pending status
	stageEnded   time.Time // first record with a terminal status
	gateOpened   time.Time // first awaiting-approval record
	lastProgress time.Time
	missing      map[string]bool // parent spans outside the session ("trace/span")
	spans        int
}

// hostSep joins a host name and its source in one latestPick, so both
// come from the same record.
const hostSep = "\x1f"

// attrPick keeps the smallest non-empty value seen, so the choice does not
// depend on record order.
type attrPick string

func (p *attrPick) see(v string) {
	if v != "" && (*p == "" || attrPick(v) < *p) {
		*p = attrPick(v)
	}
}

// latestPick keeps the value of the latest record (ties: largest value).
type latestPick struct {
	v  string
	at time.Time
}

func (p *latestPick) see(v string, at time.Time) {
	if v == "" {
		return
	}
	if p.v == "" || at.After(p.at) || (at.Equal(p.at) && v > p.v) {
		p.v, p.at = v, at
	}
}

type callUsage struct {
	run   string
	usage model.Usage
	fromE bool
}

func spanKey(s *model.Span) string { return s.TraceID + "/" + s.SpanID }

// observe records the swarmwatch.* attributes of one record on its run.
func (a *runAcc) observe(at map[string]string, t time.Time) {
	if t.After(a.lastProgress) {
		a.lastProgress = t
	}
	if len(at) == 0 {
		return
	}
	a.ext.see(at[AttrRunID])
	a.extParent.see(at[AttrRunParentID])
	a.wfRun.see(at[AttrWorkflowRunID])
	a.stageID.see(at[AttrStageID])
	a.stageKind.see(at[AttrStageKind])
	a.dependsOn.see(at[AttrStageDependsOn])
	a.proposalID.see(at[AttrProposalID])
	a.host.see(firstNonEmpty(at[AttrHostID], at[attrOTelHostID]), t)
	if h := HostOf(at); h != "" {
		a.hostName.see(h+hostSep+HostSourceOf(at), t) // name and its source travel together
	}
	a.endpoint.see(at[AttrEndpoint], t)
	a.wfStatus.see(at[AttrWorkflowStatus], t)
	if st := NormStageStatus(at[AttrStageStatus]); st != "" {
		a.stageStatus.see(st, t)
		if st != StagePending && (a.stageStarted.IsZero() || t.Before(a.stageStarted)) {
			a.stageStarted = t
		}
		if stageDone(st) && (a.stageEnded.IsZero() || t.Before(a.stageEnded)) {
			a.stageEnded = t
		}
		if st == StageAwaitingApproval && (a.gateOpened.IsZero() || t.Before(a.gateOpened)) {
			a.gateOpened = t
		}
	}
}

// Assemble builds runs, edges, turns, link keys and run states for one
// session's records. All records are assumed to share runtime and session
// id; callers group with SessionKey.
func Assemble(spans []model.Span, events []model.Event) Result {
	res := Result{SpanRun: map[string]string{}, EventRun: map[int]string{}}
	if len(spans) == 0 && len(events) == 0 {
		return res
	}
	var runtime, session string
	if len(spans) > 0 {
		runtime, session = spans[0].Runtime, spans[0].SessionID
	} else {
		runtime, session = events[0].Runtime, events[0].SessionID
	}
	if runtime == model.RuntimeWrap {
		// wrap's exit records: applied to other sessions (exit.go), never
		// runs of their own.
		return res
	}

	byID := make(map[string]*model.Span, len(spans))
	for i := range spans {
		byID[spanKey(&spans[i])] = &spans[i]
	}

	accs := map[string]*runAcc{}
	get := func(key string) *runAcc {
		if a, ok := accs[key]; ok {
			return a
		}
		a := &runAcc{key: key, models: map[string]bool{}, turnSpans: map[string]bool{}, turnPrompts: map[string]bool{}, missing: map[string]bool{}}
		a.run = model.Run{ID: RunID(key), Runtime: runtime, SessionID: session, Status: model.RunOpen}
		accs[key] = a
		return a
	}
	prefix := runtime + "|" + session + "|"
	mainKey := prefix + "main"
	agentKey := func(agentID string) string { return prefix + "agent|" + agentID }
	// structKey is the run a record declares by its workflow attributes: a
	// stage is its own run (whatever agent executes it), a workflow too.
	structKey := func(at map[string]string) string {
		wf := at[AttrWorkflowRunID]
		switch {
		case wf == "":
			return ""
		case at[AttrStageID] != "":
			return prefix + "stage|" + wf + "/" + at[AttrStageID]
		default:
			return prefix + "workflow|" + wf
		}
	}

	// ownerOf walks up from a span to the nearest span that defines a run:
	// a workflow stage or workflow, a span with an agent id, or a nested
	// invoke_agent span. The root invoke_agent span (a turn of the main
	// agent) maps to the main run.
	memo := map[string]string{}
	var ownerOf func(s *model.Span, depth int) string
	var hasAgentAncestor func(p *model.Span) bool
	ownerOf = func(s *model.Span, depth int) string {
		k := spanKey(s)
		if v, ok := memo[k]; ok {
			return v
		}
		var out string
		parent := byID[s.TraceID+"/"+s.ParentSpanID]
		switch {
		case structKey(s.Attributes) != "":
			out = structKey(s.Attributes)
		case s.AgentID != "":
			out = agentKey(s.AgentID)
		case s.Kind == model.KindInvokeAgent && hasAgentAncestor(parent) && depth < 256:
			// Nested invoke_agent without an agent id (Copilot subagents):
			// the span itself is the agent instance. A turn span under a
			// plain session span (Codex session_task.turn) is a main turn.
			out = prefix + "span|" + k
		case parent != nil && depth < 256:
			out = ownerOf(parent, depth+1)
		default:
			out = mainKey
		}
		memo[k] = out
		return out
	}

	hasAgentAncestor = func(p *model.Span) bool {
		for d := 0; p != nil && d < 256; d++ {
			if p.Kind == model.KindInvokeAgent {
				return true
			}
			p = byID[p.TraceID+"/"+p.ParentSpanID]
		}
		return false
	}

	// Pass 1: spans.
	order := make([]*model.Span, 0, len(spans))
	for i := range spans {
		order = append(order, &spans[i])
	}
	sort.Slice(order, func(i, j int) bool {
		if !order[i].Start.Equal(order[j].Start) {
			return order[i].Start.Before(order[j].Start)
		}
		return spanKey(order[i]) < spanKey(order[j])
	})
	calls := map[string]*callUsage{}
	for _, s := range order {
		key := ownerOf(s, 0)
		a := get(key)
		res.SpanRun[spanKey(s)] = a.run.ID
		widen(&a.run, s.Start, s.End)
		a.observe(s.Attributes, s.End)
		a.spans++
		if a.firstSpan == nil {
			a.firstSpan = s
		}
		if s.ParentSpanID != "" && byID[s.TraceID+"/"+s.ParentSpanID] == nil {
			a.missing[s.TraceID+"/"+s.ParentSpanID] = true
		}
		if s.AgentName != "" && a.run.AgentName == "" {
			a.run.AgentName = s.AgentName
		}
		if s.AgentID != "" {
			a.run.AgentID = s.AgentID
		}
		if s.ParentAgent != "" {
			a.parentAgent = s.ParentAgent
		}
		if id := codexSpawnCall(s.Runtime, s.Name, s.ToolName, s.Attributes); id != "" {
			if a.spawnedBy == nil {
				a.spawnedBy = map[string]time.Time{}
			}
			a.spawnedBy[id] = s.Start
		}
		switch s.Kind {
		case model.KindInvokeAgent:
			a.turnSpans[spanKey(s)] = true
			a.completed = true // spans are exported when they end
			if s.StatusError {
				a.sawTurnError = true
			}
		case model.KindExecuteTool:
			a.toolSpans++
		case model.KindChat:
			if s.Model != "" {
				a.models[s.Model] = true
			}
			if s.Usage.Reported {
				ck := callKey(s.Attributes["request_id"], "span:"+spanKey(s))
				mergeCall(calls, ck, a.run.ID, s.Usage, false)
			}
		}
	}

	// Pass 2: events. An event joins its declared stage or workflow, else
	// its agent id's run, else the run of its span, else the main run.
	for i := range events {
		e := &events[i]
		var key string
		switch {
		case structKey(e.Attributes) != "":
			key = structKey(e.Attributes)
		case e.AgentID != "":
			key = agentKey(e.AgentID)
		case e.SpanID != "" && byID[e.TraceID+"/"+e.SpanID] != nil:
			key = ownerOf(byID[e.TraceID+"/"+e.SpanID], 0)
		default:
			key = mainKey
		}
		a := get(key)
		res.EventRun[i] = a.run.ID
		widen(&a.run, e.Time, e.Time)
		a.observe(e.Attributes, e.Time)
		if e.AgentID != "" {
			a.run.AgentID = e.AgentID
		}
		if e.ParentAgent != "" {
			a.parentAgent = e.ParentAgent
		}
		if n := e.Attributes["agent.name"]; n != "" && a.run.AgentName == "" {
			a.run.AgentName = n
		}
		if n := e.Attributes["agent_type"]; n != "" && a.run.AgentName == "" {
			a.run.AgentName = n
		}
		if e.Model != "" {
			a.models[e.Model] = true
		}
		if p := e.Attributes["prompt.id"]; p != "" && key == mainKey {
			a.turnPrompts[p] = true
		}
		// Any event that reports usage is a model call (Claude Code
		// api_request, Codex sse_event response.completed, Gemini CLI
		// api_response, ...).
		if e.Usage.Reported || e.Name == "claude_code.api_request" {
			ck := callKey(e.Attributes["request_id"], "event:"+e.Time.String()+e.Model)
			mergeCall(calls, ck, a.run.ID, e.Usage, true)
		}
		if e.Name == "codex.tool_result" {
			if id := codexSpawnCall(e.Runtime, "", e.Attributes["tool_name"], e.Attributes); id != "" {
				if a.spawnCalls == nil {
					a.spawnCalls = map[string]time.Time{}
				}
				a.spawnCalls[id] = e.Time
			}
		}
		switch e.Name {
		case "claude_code.subagent_completed":
			a.completed = true
		case "claude_code.tool_result", "codex.tool_result":
			a.toolEvents++
		case "claude_code.api_error":
			a.sawTurnError = true
		}
	}

	byRun := map[string]*runAcc{}
	for _, a := range accs {
		byRun[a.run.ID] = a
		// Workflow structure decides completion of stage and workflow runs.
		if st := a.stageStatus.v; st != "" && stageDone(st) {
			a.completed = true
			if st == StageFailed || st == StageRejected {
				a.sawTurnError = true
			}
		}
		if done, failed := workflowDone(a.wfStatus.v); done && a.stageID == "" {
			a.completed = true
			a.sawTurnError = a.sawTurnError || failed
		}
	}

	// Usage: each model call counted once.
	for _, c := range calls {
		byRun[c.run].run.Usage.Add(c.usage)
	}

	// Turns (turns.go). A subagent run seen only through spans (logs off)
	// has ended when its spans were exported.
	info := make(map[string]runInfo, len(accs))
	for _, a := range accs {
		agent := firstNonEmpty(a.run.AgentName, a.run.AgentID)
		if agent == "" && a.key == mainKey {
			agent = "main"
		}
		info[a.run.ID] = runInfo{agentName: agent, main: a.key == mainKey,
			completed: a.completed || (len(events) == 0 && a.spans > 0)}
	}
	res.Turns = deriveTurns(spans, events, res.SpanRun, res.EventRun, info)
	openTurns := map[string]int{}
	turnCount := map[string]int{}
	firstTrigger := map[string]model.TriggerKind{}
	for _, t := range res.Turns {
		turnCount[t.RunID]++
		if t.Open {
			openTurns[t.RunID]++
		}
		if t.Seq == 1 {
			firstTrigger[t.RunID] = t.TriggerKind
		}
	}

	// Edges. A run whose parent comes from the cross-run pass (a workflow
	// stage, a run answering another agent's output) gets no inferred spawn
	// edge to the session's main run.
	for _, a := range accs {
		if a.key == mainKey {
			continue
		}
		crossParent := a.stageID != "" || firstTrigger[a.run.ID] == model.TriggerAgent
		e, ok := spawnEdge(a, accs, byID, ownerOf, mainKey, agentKey, !crossParent)
		if ok {
			res.Edges = append(res.Edges, e)
		}
	}
	sort.Slice(res.Edges, func(i, j int) bool {
		if res.Edges[i].From != res.Edges[j].From {
			return res.Edges[i].From < res.Edges[j].From
		}
		return res.Edges[i].To < res.Edges[j].To
	})

	// Finalise runs.
	parentOf := map[string]string{}
	for _, e := range res.Edges {
		if e.Kind == model.EdgeSpawn {
			parentOf[e.To] = e.From
		}
	}
	for _, a := range accs {
		r := &a.run
		r.ParentID = parentOf[r.ID]
		// Prefer turn spans; fall back to prompt ids when traces are off.
		r.Turns = len(a.turnSpans)
		if r.Turns == 0 {
			r.Turns = len(a.turnPrompts)
		}
		if r.Turns == 0 && a.completed {
			r.Turns = 1
		}
		r.Turns = max(r.Turns, turnCount[r.ID])
		r.ToolCalls = max(a.toolSpans, a.toolEvents)
		r.Host, r.HostSource, _ = strings.Cut(a.hostName.v, hostSep)
		for m := range a.models {
			r.Models = append(r.Models, m)
		}
		sort.Strings(r.Models)
		// A run whose turns are all reported closed by lifecycle events has
		// completed too.
		if !a.completed && turnCount[r.ID] > 0 && openTurns[r.ID] == 0 && a.stageID == "" && a.wfRun == "" {
			a.completed = true
		}
		switch {
		case openTurns[r.ID] > 0:
			// still working, whatever earlier turns did
		case a.sawTurnError:
			r.Status = model.RunError
		case a.completed:
			r.Status = model.RunDone
		}
		if r.AgentName == "" && a.key == mainKey {
			r.AgentName = "main"
		}
		if r.AgentName == "" && a.stageID != "" {
			r.AgentName = "stage:" + string(a.stageID)
		}
		if r.AgentName == "" && a.wfRun != "" {
			r.AgentName = "workflow"
		}
	}
	for _, a := range accs {
		a.run.RootID = rootOf(a.run.ID, parentOf)
		res.Runs = append(res.Runs, a.run)
		res.States = append(res.States, a.state(openTurns[a.run.ID]))
	}
	sort.Slice(res.Runs, func(i, j int) bool {
		if !res.Runs[i].Start.Equal(res.Runs[j].Start) {
			return res.Runs[i].Start.Before(res.Runs[j].Start)
		}
		return res.Runs[i].ID < res.Runs[j].ID
	})
	sort.Slice(res.States, func(i, j int) bool { return res.States[i].RunID < res.States[j].RunID })
	// A turn whose own records name no machine ran where its run did.
	runHost := make(map[string]*model.Run, len(accs))
	for _, a := range accs {
		runHost[a.run.ID] = &a.run
	}
	for i := range res.Turns {
		if r := runHost[res.Turns[i].RunID]; res.Turns[i].Host == "" && r != nil {
			res.Turns[i].Host, res.Turns[i].HostSource = r.Host, r.HostSource
		}
	}
	res.Links = emitLinks(accs, res.Turns)
	return res
}

func (a *runAcc) state(open int) model.RunState {
	st := model.RunState{
		RunID:         a.run.ID,
		ParentID:      a.run.ParentID,
		RootID:        a.run.RootID,
		Status:        a.run.Status,
		LastProgress:  a.lastProgress,
		OpenTurns:     open,
		HostID:        a.host.v,
		Endpoint:      a.endpoint.v,
		WorkflowRunID: string(a.wfRun),
		StageID:       string(a.stageID),
		StageKind:     string(a.stageKind),
		StageStatus:   a.stageStatus.v,
		GateID:        string(a.proposalID),
	}
	if st.LastProgress.IsZero() {
		st.LastProgress = a.run.End
	}
	return st
}

func callKey(requestID, fallback string) string {
	if requestID != "" {
		return "req:" + requestID
	}
	return fallback
}

// mergeCall records a model call's usage once. Spans and events describing
// the same request (same request_id) are merged; the event wins for cost
// because only it carries the runtime's cost estimate.
func mergeCall(calls map[string]*callUsage, key, run string, u model.Usage, fromEvent bool) {
	c, ok := calls[key]
	if !ok {
		calls[key] = &callUsage{run: run, usage: u, fromE: fromEvent}
		return
	}
	if fromEvent && !c.fromE {
		c.usage.CostUSD = u.CostUSD
		c.fromE = true
	}
}

func widen(r *model.Run, start, end time.Time) {
	if start.IsZero() {
		return
	}
	if r.Start.IsZero() || start.Before(r.Start) {
		r.Start = start
	}
	if end.After(r.End) {
		r.End = end
	}
}

func rootOf(id string, parentOf map[string]string) string {
	seen := map[string]bool{}
	for parentOf[id] != "" && !seen[id] {
		seen[id] = true
		id = parentOf[id]
	}
	return id
}

// spawnEdge finds the strongest evidence for who spawned run a. With
// allowInferred false the same-session fallback is skipped.
func spawnEdge(a *runAcc, accs map[string]*runAcc, byID map[string]*model.Span,
	ownerOf func(*model.Span, int) string, mainKey string, agentKey func(string) string, allowInferred bool) (model.Edge, bool) {
	// 1. Trace: the parent span of the run's earliest span belongs to
	//    another run.
	for s := a.firstSpan; s != nil; {
		p := byID[s.TraceID+"/"+s.ParentSpanID]
		if p == nil {
			break
		}
		if k := ownerOf(p, 0); k != a.key {
			if parent, ok := accs[k]; ok {
				return model.Edge{From: parent.run.ID, To: a.run.ID, Kind: model.EdgeSpawn,
					Evidence: model.EvidenceTrace, Confidence: 1, Reason: "span parent " + p.Name}, true
			}
		}
		s = p
	}
	// 2. Explicit: the runtime stamped a parent agent id.
	if a.parentAgent != "" {
		if parent, ok := accs[agentKey(a.parentAgent)]; ok {
			return model.Edge{From: parent.run.ID, To: a.run.ID, Kind: model.EdgeSpawn,
				Evidence: model.EvidenceExplicit, Confidence: 1, Reason: "parent_agent_id"}, true
		}
	}
	if !allowInferred || strings.Contains(a.key, "|workflow|") {
		return model.Edge{}, false
	}
	// 3. Inferred: a subagent seen in a session with no parent evidence is
	//    attributed to the session's main agent. Nested subagents would be
	//    misattributed here, hence < 1.
	if parent, ok := accs[mainKey]; ok {
		return model.Edge{From: parent.run.ID, To: a.run.ID, Kind: model.EdgeSpawn,
			Evidence: model.EvidenceInferred, Confidence: 0.7, Reason: "same session, no parent id"}, true
	}
	return model.Edge{}, false
}

// codexSpawnCall returns the call id of a Codex sub-agent spawn (tool
// multi_agent_v1spawn_agent, or any *spawn_agent tool), else "".
func codexSpawnCall(runtime string, name, tool string, at map[string]string) string {
	if runtime != model.RuntimeCodex {
		return ""
	}
	if !strings.HasSuffix(tool, "spawn_agent") && !strings.HasSuffix(name, "spawn_agent") {
		return ""
	}
	return at["call_id"]
}
