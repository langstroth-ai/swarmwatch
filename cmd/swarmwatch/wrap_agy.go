package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Google Antigravity CLI (agy) exports no OpenTelemetry of its own (its
// telemetry goes to Google). In print mode (-p) it can write its progress as
// an NDJSON event stream (--output-format stream-json):
//
//	{"event":"init","conversation_id":"…","init":{…}}
//	{"event":"step_update","step_update":{"conversation_id":"…","step_index":2,
//	    "state":"ACTIVE|DONE|ERROR|CANCELED|…","step_type":"user_input|agent_response|tool",
//	    "tool_name":"read_file","duration_seconds":0.08,"usage":{…},"text_delta":"…","tool_info":{…}}}
//	{"event":"result","result":{"conversation_id":"…","status":"SUCCESS|ERROR",
//	    "duration_seconds":6.4,"num_turns":1,"usage":{…},"finished_reason":"…","response":"…"}}
//
// usage is {input_tokens, output_tokens, thinking_tokens, cache_read_tokens,
// total_tokens}: input_tokens excludes cache reads and output_tokens
// includes thinking (total = input + output). swarmwatch wrap reads that
// stream and writes GenAI spans with service.name agy: one invoke_agent
// span per turn (per result), a chat span per model call (each finished
// agent_response step with usage) and an execute_tool span per tool step.
// Only ids, names, timings, token counts and outcomes are kept: text_delta,
// response, tool_info (arguments and results) and cwd are never read into
// telemetry. Observed with agy 1.5.14 (testdata/agy).

// agyFormat is how wrap runs agy.
type agyFormat int

const (
	agyAsIs   agyFormat = iota // not print mode, or --output-format text: run unchanged (exit status only)
	agyRender                  // print mode without --output-format: add stream-json, print the text agy would have
	agyStream                  // --output-format stream-json: pass through unchanged, read along
	agyJSON                    // --output-format json: pass through unchanged, read the final object
)

// agyPlan decides how to run agy given its arguments (without argv[0]). It
// returns the arguments to run it with and the --model value, if any.
func agyPlan(args []string) (f agyFormat, out []string, modelName string) {
	print, format, formatSet := false, "", false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		value := func() string {
			if hasVal {
				return val
			}
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch name {
		case "p", "print", "prompt":
			print = true
		case "output-format":
			format, formatSet = value(), true
		case "model":
			modelName = value()
		}
	}
	switch {
	case !print:
		return agyAsIs, args, modelName
	case !formatSet:
		// Flags first: agy's own parser then reads them whatever the
		// user's argument order.
		return agyRender, append([]string{"--output-format", "stream-json"}, args...), modelName
	case format == "stream-json":
		return agyStream, args, modelName
	case format == "json":
		return agyJSON, args, modelName
	}
	return agyAsIs, args, modelName
}

type agyUsage struct {
	Input     int64 `json:"input_tokens"`
	Output    int64 `json:"output_tokens"`
	Thinking  int64 `json:"thinking_tokens"`
	CacheRead int64 `json:"cache_read_tokens"`
}

type agyStepUpdate struct {
	ConversationID  string    `json:"conversation_id"`
	StepIndex       int       `json:"step_index"`
	State           string    `json:"state"`
	StepType        string    `json:"step_type"`
	ToolName        string    `json:"tool_name"`
	DurationSeconds float64   `json:"duration_seconds"`
	Usage           *agyUsage `json:"usage"`
	TextDelta       string    `json:"text_delta"` // rendered for the user in agyRender; never exported
}

type agyResult struct {
	ConversationID  string    `json:"conversation_id"`
	Status          string    `json:"status"`
	DurationSeconds float64   `json:"duration_seconds"`
	Usage           *agyUsage `json:"usage"`
	FinishedReason  string    `json:"finished_reason"`
	Response        string    `json:"response"` // rendered for the user in agyRender; never exported
}

type agyEvent struct {
	Event          string         `json:"event"`
	ConversationID string         `json:"conversation_id"`
	StepUpdate     *agyStepUpdate `json:"step_update"`
	Result         *agyResult     `json:"result"`
}

func parseAgyEvent(line []byte) (agyEvent, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return agyEvent{}, false
	}
	var ev agyEvent
	if json.Unmarshal(line, &ev) != nil || ev.Event == "" {
		return agyEvent{}, false
	}
	return ev, true
}

// agyStepRunning are the step states that are not final.
var agyStepRunning = map[string]bool{"": true, "ACTIVE": true, "PENDING": true, "QUEUED": true,
	"RUNNING": true, "GENERATING": true, "WAITING": true}

// wspan is a span being built, converted to pdata on flush.
type wspan struct {
	trace      pcommon.TraceID
	id, parent pcommon.SpanID
	name       string
	start, end time.Time
	str        map[string]string
	ints       map[string]int64
	errType    string // non-empty: status ERROR with this error.type
}

type agyTurn struct {
	trace    pcommon.TraceID
	span     pcommon.SpanID
	start    time.Time
	sawUsage bool
}

// agyTracker turns agy's events into spans. Safe for concurrent use (the
// reader adds, a ticker flushes).
type agyTracker struct {
	mu       sync.Mutex
	model    string
	resource map[string]string
	conv     string // the main conversation: the session
	turn     *agyTurn
	steps    map[string]agyOpenStep // conversation/step index -> a running step
	pending  []wspan
}

func newAgyTracker(modelName string, resource map[string]string) *agyTracker {
	return &agyTracker{model: modelName, resource: resource, steps: map[string]agyOpenStep{}}
}

// agyOpenStep is a step seen running and not yet finished.
type agyOpenStep struct {
	first           time.Time
	conv, typ, tool string
}

func (t *agyTracker) ensureTurn(at time.Time) *agyTurn {
	if t.turn == nil {
		t.turn = &agyTurn{trace: newTraceID(), span: newSpanID(), start: at}
	}
	return t.turn
}

// startOf is when something that took dur seconds and ended at end began,
// or first when the duration is unknown.
func startOf(end, first time.Time, dur float64) time.Time {
	if dur > 0 {
		return end.Add(-time.Duration(dur * float64(time.Second)))
	}
	return first
}

func (t *agyTracker) child(name string, start, end time.Time, conv string) wspan {
	sp := wspan{trace: t.turn.trace, id: newSpanID(), parent: t.turn.span, name: name, start: start, end: end,
		str: map[string]string{"gen_ai.conversation.id": t.conv}, ints: map[string]int64{}}
	if conv != "" && conv != t.conv {
		// A step of another conversation inside this run: a subagent.
		sp.str["gen_ai.agent.id"] = conv
	}
	return sp
}

func (t *agyTracker) chatSpan(start, end time.Time, conv string, u agyUsage, errType string) wspan {
	name := "chat"
	if t.model != "" {
		name += " " + t.model
	}
	sp := t.child(name, start, end, conv)
	sp.str["gen_ai.operation.name"] = "chat"
	if t.model != "" {
		sp.str["gen_ai.request.model"] = t.model
	}
	// GenAI conventions: input_tokens includes cached tokens, output
	// includes reasoning.
	sp.ints["gen_ai.usage.input_tokens"] = u.Input + u.CacheRead
	sp.ints["gen_ai.usage.output_tokens"] = u.Output
	sp.ints["gen_ai.usage.cache_read.input_tokens"] = u.CacheRead
	if u.Thinking > 0 {
		sp.ints["gen_ai.usage.reasoning.output_tokens"] = u.Thinking
	}
	sp.errType = errType
	return sp
}

func (t *agyTracker) handle(ev agyEvent, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch ev.Event {
	case "init":
		if t.conv == "" {
			t.conv = ev.ConversationID
		}
		t.ensureTurn(at)
	case "step_update":
		if ev.StepUpdate != nil {
			t.step(*ev.StepUpdate, at)
		}
	case "result":
		if ev.Result != nil {
			t.result(*ev.Result, at)
		}
	}
}

func (t *agyTracker) step(su agyStepUpdate, at time.Time) {
	if t.conv == "" {
		t.conv = su.ConversationID
	}
	t.ensureTurn(at)
	key := su.ConversationID + "/" + strconv.Itoa(su.StepIndex)
	open, seen := t.steps[key]
	if !seen {
		open = agyOpenStep{first: at, conv: su.ConversationID, typ: su.StepType, tool: su.ToolName}
		t.steps[key] = open
	}
	first := open.first
	if agyStepRunning[su.State] {
		return
	}
	delete(t.steps, key)
	errType := ""
	if su.State != "DONE" {
		errType = strings.ToLower(su.State)
	}
	start := startOf(at, first, su.DurationSeconds)
	switch su.StepType {
	case "tool":
		t.toolSpan(su.ToolName, start, at, su.ConversationID, errType)
	case "agent_response", "planner_response":
		if su.Usage == nil {
			return
		}
		t.turn.sawUsage = true
		t.pending = append(t.pending, t.chatSpan(start, at, su.ConversationID, *su.Usage, errType))
	}
}

func (t *agyTracker) result(r agyResult, at time.Time) {
	if t.conv == "" {
		t.conv = r.ConversationID
	}
	turn := t.ensureTurn(at)
	errType := ""
	switch {
	case r.FinishedReason != "":
		errType = r.FinishedReason // print_timeout, interrupted, error
	case r.Status != "" && r.Status != "SUCCESS":
		errType = strings.ToLower(r.Status)
	}
	t.closeSteps(at, firstNonEmptyStr(errType, "unfinished"))
	start := turn.start
	if s := startOf(at, turn.start, r.DurationSeconds); s.Before(start) {
		start = s
	}
	if !turn.sawUsage && r.Usage != nil {
		// No per-call usage (json output): one span for the turn's total.
		t.pending = append(t.pending, t.chatSpan(start, at, r.ConversationID, *r.Usage, ""))
	}
	t.endTurn(start, at, errType)
}

func (t *agyTracker) toolSpan(name string, start, end time.Time, conv, errType string) {
	if name == "" {
		name = "tool"
	}
	sp := t.child("execute_tool "+name, start, end, conv)
	sp.str["gen_ai.operation.name"] = "execute_tool"
	sp.str["gen_ai.tool.name"] = name
	sp.errType = errType
	t.pending = append(t.pending, sp)
}

// closeSteps ends the tool steps still running when their turn ended (a
// model call without its usage carries nothing to report).
func (t *agyTracker) closeSteps(at time.Time, errType string) {
	keys := make([]string, 0, len(t.steps))
	for k := range t.steps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		st := t.steps[k]
		delete(t.steps, k)
		if st.typ == "tool" {
			t.toolSpan(st.tool, st.first, at, st.conv, errType)
		}
	}
}

func (t *agyTracker) endTurn(start, end time.Time, errType string) {
	turn := t.turn
	t.turn = nil
	if t.conv == "" {
		return // no session to file it under
	}
	sp := wspan{trace: turn.trace, id: turn.span, name: "invoke_agent agy", start: start, end: end,
		str: map[string]string{"gen_ai.operation.name": "invoke_agent", "gen_ai.conversation.id": t.conv}, ints: map[string]int64{},
		errType: errType}
	if t.model != "" {
		sp.str["gen_ai.request.model"] = t.model
	}
	t.pending = append(t.pending, sp)
}

// finish closes a turn the process left open when it exited.
func (t *agyTracker) finish(x processExit, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.turn == nil {
		return
	}
	errType := "unfinished"
	switch {
	case x.signal != "":
		errType = "signal_" + x.signal
	case x.code != 0:
		errType = "exit_" + strconv.Itoa(x.code)
	}
	t.closeSteps(at, errType)
	t.endTurn(t.turn.start, at, errType)
}

// jsonResult reads agy's --output-format json object (the result fields,
// at the top level or under "result").
func (t *agyTracker) jsonResult(b []byte, at time.Time) {
	var top struct {
		agyResult
		Result *agyResult `json:"result"`
	}
	if json.Unmarshal(bytes.TrimSpace(b), &top) != nil {
		return
	}
	r := top.agyResult
	if top.Result != nil {
		r = *top.Result
	}
	if r.ConversationID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.result(r, at)
}

// take returns the finished spans as OTLP and forgets them.
func (t *agyTracker) take() ptrace.Traces {
	t.mu.Lock()
	spans := t.pending
	t.pending = nil
	t.mu.Unlock()
	td := ptrace.NewTraces()
	if len(spans) == 0 {
		return td
	}
	rs := td.ResourceSpans().AppendEmpty()
	ra := rs.Resource().Attributes()
	for k, v := range t.resource {
		ra.PutStr(k, v)
	}
	ra.PutStr("service.name", model.RuntimeAgy)
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("swarmwatch-wrap")
	for _, w := range spans {
		sp := ss.Spans().AppendEmpty()
		sp.SetTraceID(w.trace)
		sp.SetSpanID(w.id)
		if !w.parent.IsEmpty() {
			sp.SetParentSpanID(w.parent)
		}
		sp.SetName(w.name)
		sp.SetKind(ptrace.SpanKindInternal)
		if strings.HasPrefix(w.name, "chat") {
			sp.SetKind(ptrace.SpanKindClient)
		}
		sp.SetStartTimestamp(pcommon.NewTimestampFromTime(w.start))
		sp.SetEndTimestamp(pcommon.NewTimestampFromTime(w.end))
		a := sp.Attributes()
		for k, v := range w.str {
			a.PutStr(k, v)
		}
		for k, v := range w.ints {
			a.PutInt(k, v)
		}
		if w.errType != "" {
			a.PutStr(model.ErrorTypeAttr, w.errType)
			sp.Status().SetCode(ptrace.StatusCodeError)
		}
	}
	return td
}

func firstNonEmptyStr(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// agyText prints the text agy prints in its default text mode, from the
// stream: the main conversation's response text as it streams, a newline
// between responses, and a final newline.
type agyText struct {
	w        io.Writer
	conv     string
	wrote    bool
	last     byte
	step     int
	turnText bool
}

func (r *agyText) write(s string) {
	if s == "" {
		return
	}
	_, _ = io.WriteString(r.w, s)
	r.wrote = true
	r.last = s[len(s)-1]
}

func (r *agyText) event(ev agyEvent) {
	switch ev.Event {
	case "init":
		if r.conv == "" {
			r.conv = ev.ConversationID
		}
	case "step_update":
		su := ev.StepUpdate
		if su == nil || su.TextDelta == "" || (su.StepType != "agent_response" && su.StepType != "planner_response") {
			return
		}
		if r.conv != "" && su.ConversationID != "" && su.ConversationID != r.conv {
			return // a subagent's text
		}
		if r.wrote && su.StepIndex != r.step && r.last != '\n' {
			r.write("\n")
		}
		r.step = su.StepIndex
		r.turnText = true
		r.write(su.TextDelta)
	case "result":
		if ev.Result != nil && !r.turnText && ev.Result.Response != "" {
			r.write(ev.Result.Response)
		}
		if r.wrote && r.last != '\n' {
			r.write("\n")
		}
		r.turnText = false
	}
}

// agyCopy reads agy's stdout, writes what the user asked for to w and feeds
// the tracker. now is the clock (tests pin it).
func agyCopy(src io.Reader, w io.Writer, f agyFormat, t *agyTracker, now func() time.Time) error {
	if f == agyJSON {
		var buf bytes.Buffer
		const maxJSON = 16 << 20
		_, err := io.Copy(w, io.TeeReader(src, &limitWriter{w: &buf, n: maxJSON}))
		t.jsonResult(buf.Bytes(), now())
		return err
	}
	text := &agyText{w: w}
	br := bufio.NewReaderSize(src, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			ev, ok := parseAgyEvent(line)
			if ok {
				t.handle(ev, now())
			}
			switch {
			case f == agyRender && ok:
				text.event(ev)
			case f == agyRender: // not an event (a warning, a crash): as is, on its own line
				if text.wrote && text.last != '\n' {
					text.write("\n")
				}
				text.write(string(line))
			default:
				if _, werr := w.Write(line); werr != nil {
					return werr
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// limitWriter keeps the first n bytes written to it and drops the rest.
type limitWriter struct {
	w io.Writer
	n int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(int64(len(p)), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}
