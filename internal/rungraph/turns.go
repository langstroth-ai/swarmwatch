package rungraph

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// TurnID derives a turn's id from its run and source key. It matches the
// cost ledger's turn subject ids (WS3) so cost and run graph join without
// mapping: the invoke_agent span id for span turns, "prompt:<prompt.id>"
// for Claude Code turns without traces, the source's swarmwatch.turn.id for
// lifecycle turns, and "run:<run id>" for a run's single synthetic turn.
func TurnID(runID, key string) string {
	kind, v, _ := strings.Cut(key, ":")
	switch kind {
	case "span":
		_, span, _ := strings.Cut(v, "/")
		return span
	case "id":
		return v
	case "prompt":
		return key
	}
	return "run:" + runID
}

// runInfo is what turn derivation needs to know about a run.
type runInfo struct {
	agentName string
	main      bool
	completed bool
}

// Turns derives the turns of one session from its records and an assembled
// Result (it uses SpanRun, EventRun and Runs). Like Assemble it is pure and
// order-independent. Assemble already fills Result.Turns; Turns is exported
// for callers that re-derive turns from stored records.
func Turns(spans []model.Span, events []model.Event, res Result) []model.Turn {
	info := map[string]runInfo{}
	for _, r := range res.Runs {
		info[r.ID] = runInfo{agentName: r.AgentName, main: r.ParentID == "" && r.AgentID == "",
			completed: r.Status == model.RunDone || r.Status == model.RunError}
	}
	return deriveTurns(spans, events, res.SpanRun, res.EventRun, info)
}

type turnAcc struct {
	t         model.Turn
	key       string
	span      *model.Span // the invoke_agent span, if any
	ownParent bool        // the invoke_agent span's parent belongs to the same run (a session span)
	synthetic bool        // one turn standing for a whole run (subagent without turn spans)
	prompt    bool        // a prompt.id turn (Claude Code without traces)

	completed    bool
	completedAt  time.Time
	removed      bool
	claimed      time.Time
	firstOutput  time.Time
	first, last  time.Time // record time range
	firstCall    time.Time
	chats        []*model.Span // model-call spans, for TTFT, endpoint and trigger
	eventTTFT    []timedInt    // ttft_ms from api_request events (traces off)
	explicitOut  model.Outcome
	errorType    string
	explicitErr  bool // the turn itself reported an error type
	refused      bool
	spanError    bool
	lastCallAt   time.Time
	lastCallOK   bool
	outLen       int64
	outLenKnown  bool
	respSeen     bool
	respNonEmpty bool
	toolSpans    int
	toolEvents   int
	explicitTool int
	blockedMS    int64
	blockedSeen  bool
	queueMS      *int64
	startMS      *int64
	calls        map[string]*callUsage
	responded    bool // a model response or error was seen (prompt turns)
}

func (a *turnAcc) seen(t time.Time) {
	if t.IsZero() {
		return
	}
	if a.first.IsZero() || t.Before(a.first) {
		a.first = t
	}
	if t.After(a.last) {
		a.last = t
	}
}

// call records a model call's outcome at time t; the latest call decides
// whether the turn ended in an error (an error followed by a successful
// retry is not a failed turn).
func (a *turnAcc) call(t time.Time, ok bool) {
	switch {
	case a.lastCallAt.IsZero() || t.After(a.lastCallAt):
		a.lastCallAt, a.lastCallOK = t, ok
	case t.Equal(a.lastCallAt):
		a.lastCallOK = a.lastCallOK && ok // ties: a failure wins, independent of order
	}
	if a.firstCall.IsZero() || t.Before(a.firstCall) {
		a.firstCall = t
	}
	a.responded = true
}

// callEvent reports whether an event from a runtime without dedicated
// handling is a model call: it reports usage, or it is a failed or refused
// outcome that is not a tool or session event (normalize sets Outcome and
// error.type for Codex, Gemini CLI and Copilot).
func callEvent(e *model.Event) bool {
	if turnEvents[e.Name] {
		return false
	}
	if e.Usage.Reported {
		return true
	}
	switch e.Outcome {
	case model.OutcomeError, model.OutcomeTimeout, model.OutcomeRefused:
		return !strings.Contains(e.Name, "tool") && !strings.Contains(e.Name, "session")
	}
	return false
}

// genericCall records a callEvent on its turn: its outcome, error type and
// usage.
func (a *turnAcc) genericCall(e *model.Event, run string) {
	switch e.Outcome {
	case model.OutcomeRefused:
		a.refused, a.responded = true, true
	case model.OutcomeError, model.OutcomeTimeout:
		a.call(e.Time, false)
		if t := e.Attributes[AttrErrorType]; t != "" {
			a.errorType = t
		} else if e.Outcome == model.OutcomeTimeout {
			a.errorType = "timeout"
		}
	default:
		start := e.Time
		if d, ok := attrInt(e.Attributes, "duration_ms"); ok {
			start = e.Time.Add(-time.Duration(d) * time.Millisecond)
		}
		a.call(start, true)
	}
	if e.Usage.Reported {
		mergeCall(a.calls, callKey(e.Attributes["request_id"], "event:"+e.Time.String()+e.Model), run, e.Usage, true)
	}
}

type timedInt struct {
	at time.Time
	v  int64
}

// finishChats derives what the turn's model-call spans say: TTFT and trigger
// from the earliest call, endpoint from the latest that names one.
func (a *turnAcc) finishChats() {
	sort.Slice(a.chats, func(i, j int) bool {
		if !a.chats[i].Start.Equal(a.chats[j].Start) {
			return a.chats[i].Start.Before(a.chats[j].Start)
		}
		return spanKey(a.chats[i]) < spanKey(a.chats[j])
	})
	for _, s := range a.chats {
		if ep := endpointOf(s.Attributes); ep != "" {
			a.t.Endpoint = ep // the latest call that names one wins
		}
	}
	if len(a.chats) == 0 {
		return
	}
	first := a.chats[0]
	if a.t.TriggerKind == "" {
		switch first.Attributes[attrCopilotInitiat] {
		case "user":
			a.t.TriggerKind = model.TriggerUser
		case "agent":
			a.t.TriggerKind = model.TriggerNotification
		case "sub-agent":
			a.t.TriggerKind = model.TriggerSpawn
		}
	}
}

// ttft is the first model call's time to first token.
func (a *turnAcc) ttft() *int64 {
	if len(a.chats) > 0 {
		if v, ok := spanTTFT(a.chats[0].Attributes); ok {
			return &v
		}
		return nil
	}
	if len(a.eventTTFT) == 0 {
		return nil
	}
	best := a.eventTTFT[0]
	for _, x := range a.eventTTFT[1:] {
		if x.at.Before(best.at) || (x.at.Equal(best.at) && x.v < best.v) {
			best = x
		}
	}
	return &best.v
}

// turnEvents are the runtime events that belong to a turn. Others (startup
// inventory, MCP connections) only count as run progress.
var turnEvents = map[string]bool{
	"claude_code.api_request": true, "claude_code.api_error": true, "claude_code.api_refusal": true,
	"claude_code.assistant_response": true, "claude_code.tool_result": true, "claude_code.user_prompt": true,
	"claude_code.tool_decision": true, "claude_code.subagent_completed": true,
	"codex.tool_result": true,
	EventTurnTriggered:  true, EventTurnClaimed: true, EventTurnFirstOutput: true, EventTurnCompleted: true, EventTurnRemoved: true,
}

func deriveTurns(spans []model.Span, events []model.Event, spanRun map[string]string, eventRun map[int]string, info map[string]runInfo) []model.Turn {
	var runtime, session string
	switch {
	case len(spans) > 0:
		runtime, session = spans[0].Runtime, spans[0].SessionID
	case len(events) > 0:
		runtime, session = events[0].Runtime, events[0].SessionID
	}
	byID := make(map[string]*model.Span, len(spans))
	for i := range spans {
		byID[spanKey(&spans[i])] = &spans[i]
	}
	accs := map[string]*turnAcc{} // run id + "|" + key
	get := func(run, key string) *turnAcc {
		k := run + "|" + key
		if a, ok := accs[k]; ok {
			return a
		}
		a := &turnAcc{key: key, explicitTool: -1, calls: map[string]*callUsage{}}
		a.t = model.Turn{ID: TurnID(run, key), RunID: run, Runtime: runtime, SessionID: session, AgentName: info[run].agentName}
		accs[k] = a
		return a
	}

	// Turn spans, and prompt ids they carry.
	promptTurn := map[string]*turnAcc{} // run|prompt id -> span turn
	spanTurns := map[string]bool{}      // runs that have span turns
	for i := range spans {
		s := &spans[i]
		if s.Kind != model.KindInvokeAgent {
			continue
		}
		run := spanRun[spanKey(s)]
		key := "span:" + spanKey(s)
		if id := s.Attributes[AttrTurnID]; id != "" {
			key = "id:" + id
		}
		a := get(run, key)
		a.span = s
		if p := byID[s.TraceID+"/"+s.ParentSpanID]; p != nil && spanRun[spanKey(p)] == run {
			a.ownParent = true
		}
		a.completed, a.completedAt = true, s.End
		spanTurns[run] = true
		if p := s.Attributes[attrPromptID]; p != "" {
			promptTurn[run+"|"+p] = a
		}
	}

	// spanTurn finds the turn a span belongs to: the nearest invoke_agent
	// ancestor-or-self owned by the same run; else an explicit turn id;
	// else the run's synthetic turn.
	memo := map[string]*turnAcc{}
	spanTurn := func(s *model.Span) *turnAcc {
		k := spanKey(s)
		if a, ok := memo[k]; ok {
			return a
		}
		run := spanRun[k]
		var out *turnAcc
		for cur, depth := s, 0; cur != nil && depth < 256; depth++ {
			if spanRun[spanKey(cur)] != run {
				break
			}
			if cur.Kind == model.KindInvokeAgent {
				key := "span:" + spanKey(cur)
				if id := cur.Attributes[AttrTurnID]; id != "" {
					key = "id:" + id
				}
				out = get(run, key)
				break
			}
			cur = byID[cur.TraceID+"/"+cur.ParentSpanID]
		}
		if out == nil {
			if id := s.Attributes[AttrTurnID]; id != "" {
				out = get(run, "id:"+id)
			} else if spanTurns[run] {
				// A run with turn spans has no synthetic turn: a span
				// outside every turn span (Codex start-up and session
				// spans, tool spans in a trace of their own) belongs to
				// the turn running at the time, or to none before the
				// first turn.
				out = containing(accs, run, s.Start)
			} else {
				out = get(run, "run")
				out.synthetic = true
			}
		}
		memo[k] = out
		return out
	}

	for i := range spans {
		s := &spans[i]
		a := spanTurn(s)
		if a == nil {
			continue
		}
		a.seen(s.Start)
		a.seen(s.End)
		applyRecordAttrs(a, s.Attributes)
		switch s.Kind {
		case model.KindInvokeAgent:
			if s.StatusError || s.Outcome == model.OutcomeError {
				a.spanError = true
			}
			if s.Outcome != "" && s.Outcome != model.OutcomeError {
				a.explicitOut = s.Outcome
			}
			if s.Attributes[AttrErrorType] != "" {
				a.errorType, a.explicitErr = s.Attributes[AttrErrorType], true
			}
		case model.KindChat:
			ok := !s.StatusError && s.Outcome != model.OutcomeError
			a.call(s.Start, ok)
			if s.Outcome == model.OutcomeRefused {
				a.refused = true
			}
			if s.Usage.Reported {
				mergeCall(a.calls, callKey(s.Attributes["request_id"], "span:"+spanKey(s)), a.t.RunID, s.Usage, false)
			}
			a.chats = append(a.chats, s)
		case model.KindExecuteTool:
			a.toolSpans++
		}
		if isBlockedOnUser(s) {
			a.blockedSeen = true
			if v, ok := attrInt(s.Attributes, AttrBlockedOnUser, "duration_ms"); ok {
				a.blockedMS += v
			} else if !s.End.IsZero() {
				a.blockedMS += s.End.Sub(s.Start).Milliseconds()
			}
		}
	}

	// Events: those that name their turn (turn id, span, prompt id) first,
	// then the rest by time, so the result does not depend on input order.
	type placed struct {
		e *model.Event
		a *turnAcc
	}
	var assigned, deferred []placed
	for i := range events {
		e := &events[i]
		if !turnEvents[e.Name] && e.Attributes[AttrTurnID] == "" && !callEvent(e) {
			continue
		}
		run := eventRun[i]
		var a *turnAcc
		switch {
		case e.Attributes[AttrTurnID] != "":
			a = get(run, "id:"+e.Attributes[AttrTurnID])
		case e.SpanID != "" && byID[e.TraceID+"/"+e.SpanID] != nil && spanRun[e.TraceID+"/"+e.SpanID] == run &&
			spanTurn(byID[e.TraceID+"/"+e.SpanID]) != nil:
			a = spanTurn(byID[e.TraceID+"/"+e.SpanID])
		case e.Attributes[attrPromptID] != "" && promptTurn[run+"|"+e.Attributes[attrPromptID]] != nil:
			a = promptTurn[run+"|"+e.Attributes[attrPromptID]]
		case e.Attributes[attrPromptID] != "" && !spanTurns[run] && info[run].main:
			// Traces off: the main agent's turns are its prompt ids. A
			// subagent's events carry its parent's prompt id, so subagents
			// get one turn for the run instead (default case).
			a = get(run, "prompt:"+e.Attributes[attrPromptID])
			a.prompt = true
		default:
			deferred = append(deferred, placed{e: e, a: &turnAcc{t: model.Turn{RunID: run}}})
			continue
		}
		assigned = append(assigned, placed{e, a})
	}
	for _, p := range deferred {
		run := p.a.t.RunID
		a := containing(accs, run, p.e.Time)
		if a == nil {
			a = get(run, "run")
			a.synthetic = true
		}
		assigned = append(assigned, placed{p.e, a})
	}
	for _, p := range assigned {
		e, a := p.e, p.a
		run := a.t.RunID
		a.seen(e.Time)
		applyRecordAttrs(a, e.Attributes)
		switch e.Name {
		case "claude_code.api_request":
			// The event is logged when the call returns; it started
			// duration_ms earlier.
			start := e.Time
			if d, ok := attrInt(e.Attributes, "duration_ms"); ok {
				start = e.Time.Add(-time.Duration(d) * time.Millisecond)
			}
			a.call(start, true)
			if v, ok := attrInt(e.Attributes, "ttft_ms"); ok {
				a.eventTTFT = append(a.eventTTFT, timedInt{e.Time, v})
			}
			mergeCall(a.calls, callKey(e.Attributes["request_id"], "event:"+e.Time.String()+e.Model), run, e.Usage, true)
			if e.Outcome == model.OutcomeRefused {
				a.refused = true
			}
		case "claude_code.api_error":
			a.call(e.Time, false)
			if t := e.Attributes[AttrErrorType]; t != "" {
				a.errorType = t
			} else if c := e.Attributes["status_code"]; c != "" {
				a.errorType = "http_" + c
			}
		case "claude_code.api_refusal":
			a.refused = true
			a.responded = true
		case "claude_code.assistant_response":
			a.responded = true
			if v, ok := attrInt(e.Attributes, "response_length"); ok {
				a.respSeen = true
				if v > 0 {
					a.respNonEmpty = true
				}
			}
		case "claude_code.tool_result", "codex.tool_result":
			a.toolEvents++
		case "claude_code.user_prompt":
			if a.t.TriggeredAt.IsZero() || e.Time.Before(a.t.TriggeredAt) {
				a.t.TriggeredAt = e.Time
			}
			if a.t.TriggerKind == "" {
				a.t.TriggerKind = model.TriggerUser
			}
		case "claude_code.subagent_completed":
			a.completed, a.completedAt = true, e.Time
		case EventTurnTriggered:
			a.t.TriggeredAt = e.Time
		case EventTurnClaimed:
			if a.claimed.IsZero() || e.Time.Before(a.claimed) {
				a.claimed = e.Time
			}
		case EventTurnFirstOutput:
			if a.firstOutput.IsZero() || e.Time.Before(a.firstOutput) {
				a.firstOutput = e.Time
			}
		case EventTurnCompleted:
			a.completed = true
			if e.Time.After(a.completedAt) {
				a.completedAt = e.Time
			}
			if t := e.Attributes[AttrErrorType]; t != "" {
				a.errorType, a.explicitErr = t, true
			}
		case EventTurnRemoved:
			a.removed = true
		default:
			if callEvent(e) {
				a.genericCall(e, run)
			}
		}
	}

	out := make([]model.Turn, 0, len(accs))
	for _, a := range accs {
		out = append(out, finishTurn(a, info[a.t.RunID]))
	}
	sequence(out)
	return out
}

// containing returns the turn of run whose time range holds t, else the
// latest turn that started before t.
func containing(accs map[string]*turnAcc, run string, t time.Time) *turnAcc {
	var best *turnAcc
	for _, a := range accs {
		if a.t.RunID != run || a.synthetic {
			continue
		}
		start := a.first
		if a.span != nil {
			start = a.span.Start
		}
		if start.IsZero() || start.After(t) {
			continue
		}
		if best == nil || start.After(bestStart(best)) || (start.Equal(bestStart(best)) && a.key < best.key) {
			best = a
		}
	}
	return best
}

func bestStart(a *turnAcc) time.Time {
	if a.span != nil {
		return a.span.Start
	}
	return a.first
}

// applyRecordAttrs reads the swarmwatch.turn.* attributes any record of the
// turn may carry.
func applyRecordAttrs(a *turnAcc, at map[string]string) {
	if len(at) == 0 {
		return
	}
	if v := at[AttrTurnTriggerID]; v != "" {
		a.t.TriggerID = v
	}
	if v := at[AttrTurnTriggerKind]; v != "" {
		a.t.TriggerKind = model.TriggerKind(v)
	}
	if v := at[AttrTurnOutputID]; v != "" {
		a.t.OutputID = v
	}
	if v := at[AttrTurnOutcome]; v != "" {
		a.explicitOut = model.Outcome(v)
	}
	if v, ok := attrInt(at, AttrTurnOutputLen); ok {
		a.outLen, a.outLenKnown = v, true
	}
	if v, ok := attrInt(at, AttrTurnToolCalls); ok {
		a.explicitTool = int(v)
	}
	if v, ok := attrInt(at, AttrTurnQueueMS); ok {
		a.queueMS = &v
	}
	if v, ok := attrInt(at, AttrTurnStartMS); ok {
		a.startMS = &v
	}
	if v := firstNonEmpty(at[AttrHostID], at[attrOTelHostID]); v != "" {
		a.t.HostID = v
	}
	if v := HostOf(at); v != "" {
		a.t.Host, a.t.HostSource = v, HostSourceOf(at)
	}
	if v := at[AttrEndpoint]; v != "" && (a.t.Endpoint == "" || v < a.t.Endpoint) {
		a.t.Endpoint = v
	}
}

func finishTurn(a *turnAcc, ri runInfo) model.Turn {
	a.finishChats()
	t := a.t
	if a.span != nil {
		t.Start, t.End = a.span.Start, a.span.End
	}
	if t.Start.IsZero() {
		t.Start = firstNonZero(a.claimed, a.first)
	}
	t.LastProgress = a.last
	completed := a.completed
	switch {
	case a.synthetic && ri.completed:
		completed = true
	case a.prompt && a.responded:
		completed = true
	}
	if completed && t.End.IsZero() {
		t.End = firstNonZero(a.completedAt, a.last)
	}
	t.Open = !completed
	if t.TriggerKind == "" {
		switch {
		case a.synthetic:
			t.TriggerKind = model.TriggerSpawn
		case a.span != nil && a.span.ParentSpanID != "" && (!a.ownParent || !ri.main):
			t.TriggerKind = model.TriggerSpawn
		case a.span != nil && ri.main:
			t.TriggerKind = model.TriggerUser
		case a.prompt && !ri.main:
			t.TriggerKind = model.TriggerSpawn
		}
	}

	t.ToolCalls = max(a.toolSpans, a.toolEvents)
	if a.explicitTool >= 0 {
		t.ToolCalls = a.explicitTool
	}
	for _, c := range a.calls {
		t.Usage.Add(c.usage)
		t.ModelCalls++
	}
	// A call seen only as a failed attempt still counts as a call.
	if t.ModelCalls == 0 && !a.firstCall.IsZero() {
		t.ModelCalls = 1
	}

	if completed {
		t.Outcome = classify(a, t)
		if t.Outcome == model.OutcomeError || t.Outcome == model.OutcomeTimeout {
			t.ErrorType = a.errorType
		}
		d := t.End.Sub(t.Start).Milliseconds()
		if !t.Start.IsZero() && d >= 0 {
			t.DurationMS = &d
		}
	}

	// Timings (DESIGN.md §5.3).
	switch {
	case a.queueMS != nil:
		t.QueueMS, t.QueueEvidence = a.queueMS, model.EvidenceExplicit
	case !t.TriggeredAt.IsZero() && !a.claimed.IsZero():
		q := nonNeg(a.claimed.Sub(t.TriggeredAt).Milliseconds())
		t.QueueMS, t.QueueEvidence = &q, model.EvidenceExplicit
	}
	switch {
	case a.startMS != nil:
		t.StartMS = a.startMS
	default:
		base := firstNonZero(a.claimed, t.Start)
		target := firstNonZero(a.firstOutput, a.firstCall)
		if !base.IsZero() && !target.IsZero() {
			s := nonNeg(target.Sub(base).Milliseconds())
			t.StartMS = &s
		}
	}
	t.TTFTMS = a.ttft()
	if a.blockedSeen {
		b := a.blockedMS
		t.BlockedOnUserMS = &b
	}
	if a.removed && t.Outcome == "" {
		t.Outcome = model.OutcomeUnknown
	}
	return t
}

// classify decides a completed turn's outcome (DESIGN.md §5.3).
func classify(a *turnAcc, t model.Turn) model.Outcome {
	if a.explicitOut != "" && a.explicitOut != model.OutcomeUnknown {
		return a.explicitOut
	}
	// An error type counts only when the turn ended failing: an API error
	// followed by a successful retry is not a failed turn.
	failed := a.spanError || a.explicitErr || (!a.lastCallAt.IsZero() && !a.lastCallOK)
	et := strings.ToLower(a.errorType)
	switch {
	case a.refused:
		return model.OutcomeRefused
	case failed && (strings.Contains(et, "timeout") || strings.Contains(et, "timed_out")):
		return model.OutcomeTimeout
	case failed:
		return model.OutcomeError
	}
	if t.ToolCalls == 0 {
		switch {
		case a.outLenKnown:
			if a.outLen == 0 {
				return model.OutcomeEmpty
			}
		case a.respSeen:
			if !a.respNonEmpty {
				return model.OutcomeEmpty
			}
		case t.ModelCalls > 0 && t.Usage.Reported && t.Usage.OutputTokens == 0:
			return model.OutcomeEmpty
		}
	}
	return model.OutcomeSuccess
}

// sequence numbers turns within each run by start time and links retries:
// a later turn on the same trigger as a removed one is its retry.
func sequence(ts []model.Turn) {
	sort.Slice(ts, func(i, j int) bool {
		if ts[i].RunID != ts[j].RunID {
			return ts[i].RunID < ts[j].RunID
		}
		si, sj := turnOrderTime(ts[i]), turnOrderTime(ts[j])
		if !si.Equal(sj) {
			return si.Before(sj)
		}
		return ts[i].ID < ts[j].ID
	})
	seq, run := 0, ""
	lastOnTrigger := map[string]int{}
	for i := range ts {
		if ts[i].RunID != run {
			run, seq = ts[i].RunID, 0
			clear(lastOnTrigger)
		}
		seq++
		ts[i].Seq = seq
		if tr := ts[i].TriggerID; tr != "" {
			if j, ok := lastOnTrigger[tr]; ok {
				ts[i].RetryOf = ts[j].ID
			}
			lastOnTrigger[tr] = i
		}
	}
}

func turnOrderTime(t model.Turn) time.Time {
	return firstNonZero(t.TriggeredAt, t.Start, t.LastProgress)
}

func isBlockedOnUser(s *model.Span) bool {
	return s.Attributes["span.type"] == "tool.blocked_on_user" || s.Name == "claude_code.tool.blocked_on_user" ||
		s.Attributes[AttrBlockedOnUser] != ""
}

// spanTTFT reads time-to-first-token from a model-call span, in ms.
func spanTTFT(a map[string]string) (int64, bool) {
	if v, ok := attrInt(a, "ttft_ms", "first_content_ms"); ok {
		return v, true
	}
	for _, k := range []string{"gen_ai.response.time_to_first_chunk", "gen_ai.server.time_to_first_token"} {
		if f, err := strconv.ParseFloat(a[k], 64); err == nil && a[k] != "" {
			return int64(math.Round(f * 1000)), true
		}
	}
	return 0, false
}

// endpointOf names the inference endpoint a model call hit, when the span
// says: swarmwatch.inference.endpoint, else server.address[:port]. The
// pipeline maps addresses to scrape-target names.
func endpointOf(a map[string]string) string {
	if v := a[AttrEndpoint]; v != "" {
		return v
	}
	if h := a[AttrServerAddress]; h != "" {
		if p := a[AttrServerPort]; p != "" {
			return h + ":" + p
		}
		return h
	}
	return ""
}

func attrInt(a map[string]string, keys ...string) (int64, bool) {
	for _, k := range keys {
		v, ok := a[k]
		if !ok || v == "" {
			continue
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return int64(math.Round(f)), true
		}
	}
	return 0, false
}

func nonNeg(v int64) int64 { return max(v, 0) }

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstNonZero(ts ...time.Time) time.Time {
	for _, t := range ts {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}
