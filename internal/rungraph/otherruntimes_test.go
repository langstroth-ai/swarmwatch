package rungraph_test

import (
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// session keeps the records of one session (Assemble's contract).
func session(b model.Batch, id string) ([]model.Span, []model.Event) {
	var sp []model.Span
	var ev []model.Event
	for _, s := range b.Spans {
		if s.SessionID == id {
			sp = append(sp, s)
		}
	}
	for _, e := range b.Events {
		if e.SessionID == id {
			ev = append(ev, e)
		}
	}
	return sp, ev
}

func reportedUsage(ev []model.Event) model.Usage {
	var u model.Usage
	for _, e := range ev {
		if e.Usage.Reported {
			u.Add(e.Usage)
		}
	}
	return u
}

// Codex reports usage on codex.sse_event, not claude_code.api_request: the
// run and its turn still count the tokens of both model calls.
func TestCodexUsageFromEvents(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CodexSingleTurn)
	var id string
	for _, e := range b.Events {
		if e.Usage.Reported {
			id = e.SessionID
		}
	}
	sp, ev := session(b, id)
	want := reportedUsage(ev)
	if want.OutputTokens == 0 {
		t.Fatal("fixture has no reported usage")
	}
	res := rungraph.Assemble(sp, ev)
	var got model.Usage
	for _, r := range res.Runs {
		got.Add(r.Usage)
	}
	if got.InputTokens != want.InputTokens || got.OutputTokens != want.OutputTokens || got.CacheReadTokens != want.CacheReadTokens {
		t.Errorf("run usage %+v, want %+v", got, want)
	}
	var turnOut int64
	calls := 0
	for _, tr := range res.Turns {
		turnOut += tr.Usage.OutputTokens
		calls += tr.ModelCalls
		if tr.Outcome != model.OutcomeSuccess {
			t.Errorf("turn %s outcome %q", tr.ID, tr.Outcome)
		}
	}
	if turnOut != want.OutputTokens || calls != 2 {
		t.Errorf("turn output tokens %d calls %d, want %d and 2", turnOut, calls, want.OutputTokens)
	}
}

// A Codex call that fails (sse_event with error.type) fails its turn with
// that error type. The capture has no trace export, so the test adds the
// turn span Codex emits (session_task.turn) around the session's events.
func TestCodexErrorOutcome(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.CodexModelNotFound)
	var id string
	for _, e := range b.Events {
		if e.Outcome == model.OutcomeError {
			id = e.SessionID
		}
	}
	sp, ev := session(b, id)
	open := rungraph.Assemble(sp, ev)
	if len(open.Turns) != 1 || !open.Turns[0].Open || open.Turns[0].ModelCalls != 1 {
		t.Fatalf("without a turn span: %+v", open.Turns)
	}
	start, end := ev[0].Time, ev[0].Time
	for _, e := range ev {
		if e.Time.Before(start) {
			start = e.Time
		}
		if e.Time.After(end) {
			end = e.Time
		}
	}
	sp = append(sp, model.Span{TraceID: "t", SpanID: "turn", ParentSpanID: "session", Name: "session_task.turn",
		Kind: model.KindInvokeAgent, Runtime: model.RuntimeCodex, SessionID: id, Start: start, End: end})
	res := rungraph.Assemble(sp, ev)
	if len(res.Turns) != 1 || res.Turns[0].Outcome != model.OutcomeError || res.Turns[0].ErrorType != "model_not_found" {
		t.Errorf("turns %+v", res.Turns)
	}
}

// Gemini CLI: api_response usage counts toward the run.
func TestGeminiUsage(t *testing.T) {
	b := testfixtures.Load(t, testfixtures.GeminiSessionSynthetic)
	id := b.Events[0].SessionID
	sp, ev := session(b, id)
	want := reportedUsage(ev)
	res := rungraph.Assemble(sp, ev)
	var got model.Usage
	for _, r := range res.Runs {
		got.Add(r.Usage)
	}
	if got.OutputTokens != want.OutputTokens || got.InputTokens != want.InputTokens || want.OutputTokens == 0 {
		t.Errorf("run usage %+v, want %+v", got, want)
	}
	if len(res.Turns) == 0 {
		t.Fatal("no turns")
	}
}

// Generic call events: the latest call decides; error.type is kept; a
// tool failure alone does not fail the turn.
func TestGenericCallEventsOutcome(t *testing.T) {
	turn := model.Span{TraceID: "t", SpanID: "turn", Kind: model.KindInvokeAgent, Runtime: "x", SessionID: "s", Start: at(0), End: at(10)}
	ev := func(sec float64, name string, out model.Outcome, et string, usage bool) model.Event {
		e := model.Event{Name: name, Runtime: "x", SessionID: "s", Time: at(sec), Outcome: out, Attributes: map[string]string{}}
		if et != "" {
			e.Attributes[model.ErrorTypeAttr] = et
		}
		if usage {
			e.Usage = model.Usage{InputTokens: 3, OutputTokens: 2, Reported: true}
		}
		return e
	}
	one := func(name string, evs ...model.Event) model.Turn {
		t.Helper()
		res := rungraph.Assemble([]model.Span{turn}, evs)
		if len(res.Turns) != 1 {
			t.Fatalf("%s: turns %+v", name, res.Turns)
		}
		return res.Turns[0]
	}
	if tr := one("retried", ev(1, "x.call", model.OutcomeError, "overloaded", false), ev(2, "x.call", model.OutcomeSuccess, "", true)); tr.Outcome != model.OutcomeSuccess || tr.Usage.OutputTokens != 2 {
		t.Errorf("retried %+v", tr)
	}
	if tr := one("failed", ev(1, "x.call", model.OutcomeSuccess, "", true), ev(2, "x.call", model.OutcomeError, "rate_limited", false)); tr.Outcome != model.OutcomeError || tr.ErrorType != "rate_limited" {
		t.Errorf("failed %+v", tr)
	}
	if tr := one("timeout", ev(1, "x.call", model.OutcomeTimeout, "", false)); tr.Outcome != model.OutcomeTimeout {
		t.Errorf("timeout %+v", tr)
	}
	if tr := one("refused", ev(1, "x.call", model.OutcomeRefused, "", true)); tr.Outcome != model.OutcomeRefused {
		t.Errorf("refused %+v", tr)
	}
	if tr := one("tool", ev(1, "x.call", model.OutcomeSuccess, "", true), ev(2, "x.tool_call", model.OutcomeError, "tool_error", false)); tr.Outcome != model.OutcomeSuccess {
		t.Errorf("tool failure should not fail the turn: %+v", tr)
	}
}
