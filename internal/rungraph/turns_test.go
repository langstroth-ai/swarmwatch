package rungraph_test

import (
	"math/rand"
	"reflect"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func turnsOf(res rungraph.Result, run string) []model.Turn {
	var out []model.Turn
	for _, t := range res.Turns {
		if t.RunID == run {
			out = append(out, t)
		}
	}
	return out
}

func ms(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}

// Claude Code with traces: one turn per interaction span, keyed by its span
// id (the cost ledger's turn subject id), timings from the llm_request and
// blocked_on_user spans; subagents get one turn each.
func TestTurnsClaudeCode(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	res := rungraph.Assemble(b.Spans, b.Events)
	root := rootRun(t, res)
	main := turnsOf(res, root.ID)
	if len(main) != 1 {
		t.Fatalf("main turns = %d, want 1", len(main))
	}
	m := main[0]
	var interaction model.Span
	for _, s := range b.Spans {
		if s.Kind == model.KindInvokeAgent {
			interaction = s
		}
	}
	if m.ID != interaction.SpanID {
		t.Errorf("turn id %s, want the interaction span id %s", m.ID, interaction.SpanID)
	}
	if m.TriggerKind != model.TriggerUser || m.Outcome != model.OutcomeSuccess || m.Open {
		t.Errorf("main turn %+v", m)
	}
	if ms(m.TTFTMS) != 1315 || ms(m.StartMS) != 45 || ms(m.BlockedOnUserMS) != 1 || ms(m.DurationMS) != 6807 {
		t.Errorf("timings ttft=%d start=%d blocked=%d dur=%d", ms(m.TTFTMS), ms(m.StartMS), ms(m.BlockedOnUserMS), ms(m.DurationMS))
	}
	if m.ToolCalls != 2 || m.ModelCalls != 2 || m.Seq != 1 {
		t.Errorf("tools=%d calls=%d seq=%d", m.ToolCalls, m.ModelCalls, m.Seq)
	}
	// Turn usage adds up to run usage, run by run.
	for _, r := range res.Runs {
		var u model.Usage
		ts := turnsOf(res, r.ID)
		if len(ts) != 1 {
			t.Errorf("run %s (%s): %d turns, want 1", r.ID, r.AgentName, len(ts))
		}
		for _, x := range ts {
			u.Add(x.Usage)
			if r.ID != root.ID && (x.TriggerKind != model.TriggerSpawn || x.ID != "run:"+r.ID) {
				t.Errorf("subagent turn %+v", x)
			}
		}
		if u != r.Usage {
			t.Errorf("run %s usage %+v, turns %+v", r.AgentName, r.Usage, u)
		}
	}

	// Traces off: turns are prompt ids, keyed "prompt:<id>".
	res = rungraph.Assemble(nil, b.Events)
	root = rootRun(t, res)
	main = turnsOf(res, root.ID)
	if len(main) != 1 || main[0].ID != "prompt:074ea653-c3c8-48a7-80e9-8c5f0d5e0255" {
		t.Fatalf("events-only main turns %+v", main)
	}
	if ms(main[0].TTFTMS) != 1315 || ms(main[0].StartMS) != 23 || main[0].Outcome != model.OutcomeSuccess {
		t.Errorf("events-only timings ttft=%d start=%d outcome=%s", ms(main[0].TTFTMS), ms(main[0].StartMS), main[0].Outcome)
	}
}

// Copilot: the second root turn is the agent_idle follow-up, which the
// first chat's initiator marks as a notification.
func TestTurnsCopilot(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CopilotTaskSubagent)
	res := rungraph.Assemble(b.Spans, b.Events)
	main := turnsOf(res, rootRun(t, res).ID)
	if len(main) != 2 {
		t.Fatalf("turns = %d", len(main))
	}
	if main[0].TriggerKind != model.TriggerUser || main[1].TriggerKind != model.TriggerNotification {
		t.Errorf("triggers %s, %s", main[0].TriggerKind, main[1].TriggerKind)
	}
	if ms(main[0].TTFTMS) != 619 || main[0].ToolCalls != 2 || main[1].Seq != 2 {
		t.Errorf("turn 1 %+v", main[0])
	}
}

func TestTurnsOrderIndependent(t *testing.T) {
	for _, f := range []string{testfixtures.ClaudeCodeTwoSubagents, testfixtures.ClaudeCodeAsyncSubagent, testfixtures.CopilotTaskSubagent} {
		b := testfixtures.Load(t, f)
		want := rungraph.Assemble(b.Spans, b.Events)
		r := rand.New(rand.NewSource(2))
		for i := 0; i < 20; i++ {
			r.Shuffle(len(b.Spans), func(i, j int) { b.Spans[i], b.Spans[j] = b.Spans[j], b.Spans[i] })
			r.Shuffle(len(b.Events), func(i, j int) { b.Events[i], b.Events[j] = b.Events[j], b.Events[i] })
			got := rungraph.Assemble(b.Spans, b.Events)
			if !reflect.DeepEqual(got.Turns, want.Turns) || !reflect.DeepEqual(got.Links, want.Links) || !reflect.DeepEqual(got.States, want.States) {
				t.Fatalf("%s shuffle %d: turns/links/states differ", f, i)
			}
		}
	}
}

// lc builds a lifecycle event of a Ligus-style turn.
func lc(name string, at time.Time, agent, turn string, attrs map[string]string) model.Event {
	a := map[string]string{rungraph.AttrTurnID: turn}
	for k, v := range attrs {
		a[k] = v
	}
	return model.Event{Name: name, Runtime: model.RuntimeLigus, SessionID: "chat-1", AgentID: agent, Time: at, Attributes: a}
}

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func at(sec float64) time.Time { return t0.Add(time.Duration(sec * float64(time.Second))) }

// Phase-1 acceptance 3: an empty agent reply is empty; a stream that never
// completes after its host dies is abandoned (by the stall evaluator, which
// runs on a ticker), and so is one that goes stale.
func TestAcceptance3_EmptyAndAbandoned(t *testing.T) {
	events := []model.Event{
		// Empty reply: completed, blank body, no tools.
		lc(rungraph.EventTurnTriggered, at(0), "drafter", "m-1", map[string]string{rungraph.AttrTurnTriggerID: "u-1", rungraph.AttrTurnTriggerKind: "user"}),
		lc(rungraph.EventTurnClaimed, at(1), "drafter", "m-1", map[string]string{rungraph.AttrHostID: "laptop"}),
		lc(rungraph.EventTurnFirstOutput, at(2), "drafter", "m-1", nil),
		lc(rungraph.EventTurnCompleted, at(9), "drafter", "m-1", map[string]string{rungraph.AttrTurnOutputLen: "0", rungraph.AttrTurnToolCalls: "0"}),
		// Never completes; its host goes away.
		lc(rungraph.EventTurnTriggered, at(10), "shipper", "m-2", map[string]string{rungraph.AttrTurnTriggerID: "u-2", rungraph.AttrTurnTriggerKind: "user"}),
		lc(rungraph.EventTurnClaimed, at(12), "shipper", "m-2", map[string]string{rungraph.AttrHostID: "worker-1"}),
		lc(rungraph.EventTurnFirstOutput, at(13), "shipper", "m-2", nil),
		// Never completes; nothing heard for an hour.
		lc(rungraph.EventTurnClaimed, at(20), "reviewer", "m-3", map[string]string{rungraph.AttrHostID: "laptop"}),
	}
	res := rungraph.Assemble(nil, events)
	byID := map[string]model.Turn{}
	for _, x := range res.Turns {
		byID[x.ID] = x
	}
	empty := byID["m-1"]
	if empty.Outcome != model.OutcomeEmpty || empty.Open || ms(empty.QueueMS) != 1000 || ms(empty.StartMS) != 1000 ||
		empty.QueueEvidence != model.EvidenceExplicit || ms(empty.DurationMS) != 8000 || empty.HostID != "laptop" {
		t.Errorf("empty turn %+v queue=%d start=%d", empty, ms(empty.QueueMS), ms(empty.StartMS))
	}
	if !byID["m-2"].Open || byID["m-2"].Outcome != "" || !byID["m-3"].Open {
		t.Fatalf("open turns: %+v %+v", byID["m-2"], byID["m-3"])
	}

	var open []model.Turn
	for _, x := range res.Turns {
		if x.Open {
			open = append(open, x)
		}
	}
	snap := rungraph.Snapshot{Now: at(60), Runs: openRuns(res), Turns: open, Hosts: map[string]model.HostLiveness{
		"worker-1": {HostID: "worker-1", LastSeen: at(14), OfflineAt: at(30)},
		"laptop":   {HostID: "laptop", LastSeen: at(59)},
	}}
	verdict := func(ss []model.Stall, kind, id string) *model.Stall {
		for i := range ss {
			if ss[i].SubjectKind == kind && ss[i].SubjectID == id {
				return &ss[i]
			}
		}
		return nil
	}
	p := rungraph.DefaultStallPolicy()
	ss := rungraph.Evaluate(p, snap)
	if v := verdict(ss, "turn", "m-2"); v == nil || v.State != string(model.OutcomeAbandoned) || v.Reason != model.StallHostOffline {
		t.Errorf("host death: %+v", v)
	}
	if v := verdict(ss, "turn", "m-3"); v != nil {
		t.Errorf("m-3 should not be judged yet: %+v", v)
	}
	if v := verdict(ss, "run", byID["m-2"].RunID); v == nil || v.Reason != model.StallHostOffline || v.State != string(model.RunStalled) {
		t.Errorf("run on dead host: %+v", v)
	}
	// An hour later the silent turn is abandoned as stale.
	snap.Now = at(3700)
	snap.Hosts["laptop"] = model.HostLiveness{HostID: "laptop", LastSeen: at(3699)}
	ss = rungraph.Evaluate(p, snap)
	if v := verdict(ss, "turn", "m-3"); v == nil || v.State != string(model.OutcomeAbandoned) || v.Reason != model.StallUnknown {
		t.Errorf("stale turn: %+v", v)
	}
}

func openRuns(res rungraph.Result) []model.RunState {
	status := map[string]model.RunStatus{}
	for _, r := range res.Runs {
		status[r.ID] = r.Status
	}
	var out []model.RunState
	for _, s := range res.States {
		if status[s.RunID] == model.RunOpen {
			out = append(out, s)
		}
	}
	return out
}

// Claude Code: an api_refusal makes the turn refused; an api_error whose
// retry succeeded does not make it an error; a final timeout error is a
// timeout; a reply with no text and no tools is empty.
func TestOutcomesClaudeEvents(t *testing.T) {
	ev := func(name string, sec float64, prompt string, attrs map[string]string) model.Event {
		a := map[string]string{"prompt.id": prompt}
		for k, v := range attrs {
			a[k] = v
		}
		return model.Event{Name: "claude_code." + name, Runtime: model.RuntimeClaudeCode, SessionID: "s", Time: at(sec), Attributes: a}
	}
	events := []model.Event{
		ev("user_prompt", 0, "p1", nil), ev("api_refusal", 1, "p1", nil),
		ev("user_prompt", 10, "p2", nil), ev("api_error", 11, "p2", map[string]string{"status_code": "529"}),
		ev("api_request", 13, "p2", map[string]string{"request_id": "r2", "output_tokens": "5"}),
		ev("assistant_response", 13, "p2", map[string]string{"response_length": "12"}),
		ev("user_prompt", 20, "p3", nil), ev("api_error", 21, "p3", map[string]string{"error.type": "request_timeout"}),
		ev("user_prompt", 30, "p4", nil), ev("api_request", 31, "p4", map[string]string{"request_id": "r4"}),
		ev("assistant_response", 31, "p4", map[string]string{"response_length": "0"}),
		ev("user_prompt", 40, "p5", nil), // no reply yet: open
	}
	res := rungraph.Assemble(nil, events)
	want := map[string]model.Outcome{"prompt:p1": model.OutcomeRefused, "prompt:p2": model.OutcomeSuccess,
		"prompt:p3": model.OutcomeTimeout, "prompt:p4": model.OutcomeEmpty, "prompt:p5": ""}
	for _, x := range res.Turns {
		if w, ok := want[x.ID]; !ok || x.Outcome != w {
			t.Errorf("%s: outcome %q, want %q", x.ID, x.Outcome, w)
		}
		if (x.ID == "prompt:p5") != x.Open {
			t.Errorf("%s open=%v", x.ID, x.Open)
		}
	}
	if len(res.Turns) != 5 || res.Runs[0].Status != model.RunOpen {
		t.Errorf("turns=%d run status=%s", len(res.Turns), res.Runs[0].Status)
	}
}
