package ligus

import (
	"sort"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Turns: a `reply` state fact is one agent or assistant reply as the
// exporting device's projection holds it (ids, role, kind, runtime,
// trigger, claim, streaming flag, tool-call count, output size). A reply
// first seen starts a turn; one seen no longer streaming finishes it. The
// `turn` measurement fact, recorded by the device that ran the turn, adds
// its duration, error flag and tags (task class, role, arm, parcel).

func isAgentRole(role string) bool { return role == "assistant" || role == "agent" }

func (m *Mapper) reply(f Fact) {
	id, chat := uuidAttr(f, "ligus.turn.id"), uuidAttr(f, "ligus.chat.id")
	role := f.str("ligus.message.role")
	kind := f.str("ligus.message.kind")
	if id == "" || chat == "" || !isAgentRole(role) || (kind != "" && kind != "message") {
		return // proposals, results and hand-off summaries are not turns
	}
	obs := f.At()
	ws := m.ws(f)
	agent := m.agentOf(f)
	size, tools := f.int("ligus.turn.output_bytes"), f.int("ligus.turn.tool_calls")
	streaming := f.flag("ligus.turn.streaming")
	ts, existed := m.st.Turns[id]
	if !existed {
		created := f.ms("ligus.turn.created_at_ms")
		if created.IsZero() {
			created = obs
		}
		ts = &turnState{Row: store.LigusTurn{
			MessageID: id, SpanID: TurnSpanID(id), WorkspaceID: ws, ChatID: chat, AgentID: agent, AgentName: AgentLabel(agent),
			Role: role, MsgKind: "message", TriggerID: uuidAttr(f, "ligus.turn.trigger_id"), RunID: RunIDFor(chat, agent),
			CreatedAt: created, TriggeredAt: f.ms("ligus.turn.triggered_at_ms"),
		}, LastAct: obs}
		m.st.Turns[id] = ts
		if p, ok := m.st.Pending[id]; ok {
			ts.Measure = p
			ts.Tags = copyAttrs(p.Tags)
			delete(m.st.Pending, id)
		}
	}
	t := &ts.Row
	t.RuntimeID = m.ident(f.str("ligus.runtime.id"))
	if h := m.pid(f.str("ligus.host.id_hash")); h != "" {
		t.HostID = h
	}
	t.ToolCalls = int(tools)
	if size != ts.Size || tools != ts.Tools {
		ts.LastAct = obs
	}
	ts.Size, ts.Tools = size, tools
	if !existed {
		trigKind := ""
		switch r := f.str("ligus.turn.trigger_role"); {
		case isAgentRole(r):
			trigKind = "agent"
		case r == "user":
			trigKind = "user"
		}
		if !t.TriggeredAt.IsZero() {
			m.turnEvent(EventTurnTriggered, t, t.TriggeredAt, trigKind, nil)
		}
		// Ligus doesn't export when a device claimed the trigger: the reply
		// being appended is when work started.
		m.turnEvent(EventTurnClaimed, t, t.CreatedAt, trigKind, nil)
		if trigKind == "agent" {
			if trig, ok := m.st.Turns[t.TriggerID]; ok && trig.Row.AgentID != t.AgentID {
				m.edge(chat, model.Edge{
					From: trig.Row.RunID, To: t.RunID, Kind: model.EdgeHandoff,
					Evidence: model.EvidenceExplicit, Confidence: 1, Reason: "reply's trigger is another agent's reply",
				})
			}
		}
	}
	if ts.Done {
		if t.Outcome == model.OutcomeAbandoned && !streaming {
			// Completed after it was given up on: correct the row; the
			// abandoned span already written stays (spans are immutable).
			t.Outcome, t.CompletedAt, t.BodyLen, t.Streaming = m.outcome(ts), m.end(ts, obs), int(size), false
			m.upd.turns[id] = *t
			m.turnEvent(EventTurnCompleted, t, t.CompletedAt, "", withTags(m.completedAttrs(t), ts.Tags))
		}
		return
	}
	if streaming && size > 0 && t.FirstChunk.IsZero() {
		// Observed, not recorded: as early as the export interval allows.
		t.FirstChunk = obs
		m.turnEvent(EventTurnFirstOutput, t, obs, "", nil)
	}
	t.Streaming = streaming
	if !streaming {
		m.finish(ts, m.outcome(ts), m.end(ts, obs))
		return
	}
	m.upd.turns[id] = *t
}

// outcome is the turn's outcome once it is no longer streaming: an error
// when the running device measured one, empty with no output and no tool
// call, else success.
func (m *Mapper) outcome(ts *turnState) model.Outcome {
	switch {
	case ts.Measure != nil && ts.Measure.Error:
		return model.OutcomeError
	case ts.Size == 0 && ts.Tools == 0:
		return model.OutcomeEmpty
	}
	return model.OutcomeSuccess
}

// end is when the turn ended: from its measurement when the running device
// recorded one, else when it was seen finished.
func (m *Mapper) end(ts *turnState, obs time.Time) time.Time {
	end := obs
	if p := ts.Measure; p != nil {
		switch {
		case p.Duration > 0:
			end = ts.Row.CreatedAt.Add(time.Duration(p.Duration) * time.Millisecond)
		case !p.At.IsZero():
			end = p.At
		}
	}
	if end.Before(ts.Row.CreatedAt) {
		end = ts.Row.CreatedAt
	}
	return end
}

func (m *Mapper) completedAttrs(t *store.LigusTurn) map[string]string {
	return map[string]string{
		AttrTurnOutcome: string(t.Outcome), AttrTurnOutputLen: strconv.Itoa(t.BodyLen), AttrTurnToolCalls: strconv.Itoa(t.ToolCalls),
	}
}

// turnEvent emits a turn lifecycle event carrying the turn's link attributes.
func (m *Mapper) turnEvent(name string, t *store.LigusTurn, at time.Time, trigKind string, extra map[string]string) {
	a := map[string]string{AttrTurnID: t.MessageID, AttrTurnOutputID: t.MessageID, AttrWorkspace: t.WorkspaceID}
	if t.TriggerID != "" {
		a[AttrTurnTriggerID] = t.TriggerID
		if trigKind != "" {
			a[AttrTurnTriggerKind] = trigKind
		}
	}
	if t.AgentName != "" {
		a["agent.name"] = t.AgentName
	}
	if t.HostID != "" {
		a[AttrHostID] = t.HostID
	}
	for k, v := range extra {
		a[k] = v
	}
	m.batch.Events = append(m.batch.Events, model.Event{
		Name: name, Runtime: model.RuntimeLigus, Time: at, SessionID: t.ChatID, AgentID: t.AgentID, Attributes: a,
	})
}

// finish ends a turn and writes its span.
func (m *Mapper) finish(ts *turnState, outcome model.Outcome, end time.Time) {
	t := &ts.Row
	ts.Done = true
	t.Outcome, t.CompletedAt, t.Streaming = outcome, end, false
	t.BodyLen = int(ts.Size)
	if outcome == model.OutcomeAbandoned {
		t.BodyLen = 0
	}
	m.upd.turns[t.MessageID] = *t

	attrs := map[string]string{
		AttrTurnID:                    t.MessageID,
		AttrTurnOutputID:              t.MessageID,
		AttrTurnOutcome:               string(outcome),
		AttrTurnOutputLen:             strconv.Itoa(t.BodyLen),
		AttrTurnToolCalls:             strconv.Itoa(t.ToolCalls),
		"swarmwatch.turn.duration_ms": ms64(end.Sub(t.CreatedAt)),
		AttrWorkspace:                 t.WorkspaceID,
		AttrMessageKind:               t.MsgKind,
	}
	if t.AgentID != "" {
		attrs["gen_ai.agent.id"] = t.AgentID
	}
	if t.TriggerID != "" {
		attrs[AttrTurnTriggerID] = t.TriggerID
	}
	if t.RuntimeID != "" {
		attrs[AttrRuntimeID] = t.RuntimeID
	}
	if t.HostID != "" {
		attrs[AttrHostID] = t.HostID
	}
	if q, ok := QueueTime(*t); ok {
		attrs[AttrTurnQueueMS] = ms64(q)
	}
	if s, ok := StartTime(*t); ok {
		attrs[AttrTurnStartMS] = ms64(s)
	}
	name := "invoke_agent"
	if t.AgentName != "" {
		name += " " + t.AgentName
	}
	m.batch.Spans = append(m.batch.Spans, model.Span{
		TraceID: chatTrace(t.ChatID), SpanID: t.SpanID, Name: name, Kind: model.KindInvokeAgent, Runtime: model.RuntimeLigus,
		SessionID: t.ChatID, AgentID: t.AgentID, AgentName: t.AgentName, Start: t.CreatedAt, End: end,
		Outcome: outcome, StatusError: outcome == model.OutcomeError, Attributes: attrs,
	})
	if outcome != model.OutcomeAbandoned {
		m.turnEvent(EventTurnCompleted, t, end, "", withTags(m.completedAttrs(t), ts.Tags))
	}
}

// QueueTime is trigger → claim (or → reply appended when nothing claimed).
func QueueTime(t store.LigusTurn) (time.Duration, bool) {
	if t.TriggeredAt.IsZero() {
		return 0, false
	}
	end := t.ClaimedAt
	if end.IsZero() {
		end = t.CreatedAt
	}
	if end.Before(t.TriggeredAt) {
		return 0, true
	}
	return end.Sub(t.TriggeredAt), true
}

// StartTime is claim (or reply appended) → first output seen. With facts
// the first output is an observation, so this is as coarse as the export
// interval.
func StartTime(t store.LigusTurn) (time.Duration, bool) {
	if t.FirstChunk.IsZero() {
		return 0, false
	}
	from := t.CreatedAt
	if !t.ClaimedAt.IsZero() && t.ClaimedAt.After(from) {
		from = t.ClaimedAt
	}
	if t.FirstChunk.Before(from) {
		return 0, true
	}
	return t.FirstChunk.Sub(from), true
}

// Sweep finalises in-flight replies whose output has not grown for
// StaleAfter as abandoned (the stream never completed; its host went away).
// now is wall time in live tailing; tests pass a fixed time.
func (m *Mapper) Sweep(now time.Time) {
	ids := make([]string, 0)
	for id, ts := range m.st.Turns {
		if !ts.Done && now.Sub(ts.LastAct) > m.cfg.StaleAfter {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		ts := m.st.Turns[id]
		m.finish(ts, model.OutcomeAbandoned, ts.LastAct)
	}
}

// turnMeasure maps a `turn` measurement fact: its duration and error flag
// time the turn's span, and its enum tags ride the completion event.
func (m *Mapper) turnMeasure(f Fact) {
	id := uuidAttr(f, "ligus.turn.id")
	if id == "" {
		return
	}
	tags := map[string]string{}
	if c := TaskClass(f.str("ligus.task.class")); c != "" {
		tags[AttrTaskClass] = c
	}
	if v := oneOf(f.str("ligus.agent.role"), roles, ""); v != "" {
		tags[AttrAgentRole] = v
	}
	if v := oneOf(f.str("ligus.route.arm"), arms, ""); v != "" {
		tags[AttrExperimentArm] = v
	}
	if v := oneOf(f.str("ligus.route.upstream_arm"), upstreamArms, ""); v != "" {
		tags["ligus.experiment.upstream_arm"] = v
	}
	if f.flag("ligus.turn.handoff_parcel") {
		tags[AttrHandoffParcel] = "true"
	}
	errored := f.flag("ligus.turn.error")
	if errored {
		tags["ligus.turn.error_kind"] = oneOf(snake(f.str("ligus.turn.error_kind")), stopReasons, "other")
	}
	if f.has("ligus.turn.tests_passed") {
		tags["ligus.turn.tests_passed"] = strconv.FormatBool(f.flag("ligus.turn.tests_passed"))
	}
	p := &measure{At: f.At(), Duration: f.int("ligus.turn.duration_ms"), Error: errored, Tags: tags}
	ts, ok := m.st.Turns[id]
	if !ok {
		m.st.Pending[id] = p
		return
	}
	ts.Measure = p
	m.tagTurn(ts, tags)
}

// tagTurn merges tags into a turn. A turn still running carries them on its
// completion event; a finished one gets its completion event again with
// them (same time and outcome, so the assembled turn is unchanged); an
// abandoned one gets its claim event again (claims fold to the earliest).
func (m *Mapper) tagTurn(ts *turnState, tags map[string]string) {
	if len(tags) == 0 {
		return
	}
	if ts.Tags == nil {
		ts.Tags = map[string]string{}
	}
	for k, v := range tags {
		ts.Tags[k] = v
	}
	if !ts.Done {
		return
	}
	t := &ts.Row
	if t.Outcome == model.OutcomeAbandoned {
		m.turnEvent(EventTurnClaimed, t, t.CreatedAt, "", withTags(map[string]string{}, ts.Tags))
		return
	}
	m.turnEvent(EventTurnCompleted, t, t.CompletedAt, "", withTags(m.completedAttrs(t), ts.Tags))
}
