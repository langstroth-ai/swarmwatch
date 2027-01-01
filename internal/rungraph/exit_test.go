package rungraph

import (
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

func exitResult(status model.RunStatus, open bool, end time.Time) Result {
	return Result{
		Runs:   []model.Run{{ID: "r1", Status: status, End: end}},
		Turns:  []model.Turn{{ID: "t1", RunID: "r1", Open: open, Start: end.Add(-time.Second)}},
		States: []model.RunState{{RunID: "r1", Status: status, OpenTurns: map[bool]int{true: 1}[open]}},
		Links:  []model.RunLink{{RunID: "r1", Role: model.LinkProvides, Key: KeyRun + "wrap_a"}, {RunID: "r1", Role: model.LinkNeeds, Key: KeyRun + "wrap_p"}},
	}
}

func TestApplyExit(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		status   model.RunStatus
		open     bool
		end      time.Time
		exit     Exit
		want     model.RunStatus
		outcome  model.Outcome
		errType  string
		stayOpen bool
	}{
		{"failed exit closes open run", model.RunOpen, true, t0, Exit{Time: t0.Add(time.Second), Code: 1}, model.RunError, model.OutcomeError, "exit_1", false},
		{"signal", model.RunOpen, true, t0, Exit{Time: t0, Signal: "SIGKILL"}, model.RunError, model.OutcomeError, "signal_SIGKILL", false},
		{"clean exit abandons the open turn", model.RunOpen, true, t0, Exit{Time: t0}, model.RunDone, model.OutcomeAbandoned, "", false},
		{"finished runs keep their status", model.RunDone, false, t0, Exit{Time: t0, Code: 130}, model.RunDone, "", "", false},
		{"session resumed after the exit", model.RunOpen, true, t0.Add(time.Minute), Exit{Time: t0, Code: 1}, model.RunOpen, "", "", true},
		{"no exit", model.RunOpen, true, t0, Exit{}, model.RunOpen, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := exitResult(tc.status, tc.open, tc.end)
			ApplyExit(&res, tc.exit)
			if res.Runs[0].Status != tc.want || res.States[0].Status != tc.want {
				t.Errorf("status run %s state %s, want %s", res.Runs[0].Status, res.States[0].Status, tc.want)
			}
			tr := res.Turns[0]
			if tr.Open != tc.stayOpen || tr.Outcome != tc.outcome || tr.ErrorType != tc.errType {
				t.Errorf("turn %+v", tr)
			}
		})
	}
}

func TestExitFromEventAndExternalIDs(t *testing.T) {
	at := time.Unix(10, 0)
	x, ok := ExitFromEvent(model.Event{Name: EventRunExited, Time: at, Attributes: map[string]string{AttrExitCode: "3"}})
	if !ok || x.Code != 3 || !x.Failed() || x.ErrorType() != "exit_3" {
		t.Errorf("exit %+v %v", x, ok)
	}
	if x, ok := ExitFromEvent(model.Event{Name: EventRunExited, Attributes: map[string]string{AttrExitSignal: "SIGTERM"}}); !ok || x.ErrorType() != "signal_SIGTERM" {
		t.Errorf("signal %+v", x)
	}
	if _, ok := ExitFromEvent(model.Event{Name: EventRunExited}); ok {
		t.Error("an exit without status")
	}
	if _, ok := ExitFromEvent(model.Event{Name: "other", Attributes: map[string]string{AttrExitCode: "0"}}); ok {
		t.Error("another event")
	}
	if ids := ExternalRunIDs(exitResult(model.RunOpen, true, at)); len(ids) != 1 || ids[0] != "wrap_a" {
		t.Errorf("ids %v", ids)
	}
	// Exit records assemble into nothing.
	res := Assemble(nil, []model.Event{{Name: EventRunExited, Runtime: model.RuntimeWrap, SessionID: "wrap_a", Time: at}})
	if len(res.Runs)+len(res.Turns)+len(res.Links) != 0 {
		t.Errorf("wrap session assembled into %+v", res)
	}
}
