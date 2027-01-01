package rungraph

import (
	"strconv"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Process exits (`swarmwatch wrap`).
//
// A runtime that dies without reporting an error (a dropped websocket, a
// crash, a kill) leaves its run open, and the stall evaluator eventually
// calls it stalled. `swarmwatch wrap` knows better: it saw the process exit.
// It sends one EventRunExited log record per wrapped process, with
// service.name swarmwatch-wrap (model.RuntimeWrap) and the wrap's run id as
// both session.id and AttrRunID. The record does not know the runtime's own
// session id, so it is stored in a session of its own and joined by run id:
// the pipeline loads the exits for every run:<id> key a session provides and
// calls ApplyExit after Assemble.
const (
	EventRunExited = "swarmwatch.run.exited"
	AttrExitCode   = "process.exit.code"            // the exit status; absent when a signal ended the process
	AttrExitSignal = "swarmwatch.run.exit_signal"   // e.g. SIGKILL
	AttrWrapRT     = "swarmwatch.wrap.runtime_name" // what wrap was told the command is (informational)
)

// exitGrace is how far records may run past an exit and still belong to the
// process that exited (clock rounding, a final export racing the exit).
// Records later than that mean another process resumed the session.
const exitGrace = 5 * time.Second

// Exit is how a wrapped process ended.
type Exit struct {
	Time   time.Time
	Code   int
	Signal string
}

// Failed reports whether the process ended with a non-zero status or a signal.
func (e Exit) Failed() bool { return e.Code != 0 || e.Signal != "" }

// ErrorType is the error.type a failed exit gives the work it cut short.
func (e Exit) ErrorType() string {
	if e.Signal != "" {
		return "signal_" + e.Signal
	}
	return "exit_" + strconv.Itoa(e.Code)
}

// ExitFromEvent reads an EventRunExited record.
func ExitFromEvent(ev model.Event) (Exit, bool) {
	if ev.Name != EventRunExited {
		return Exit{}, false
	}
	x := Exit{Time: ev.Time, Signal: strings.TrimSpace(ev.Attributes[AttrExitSignal])}
	if c, err := strconv.Atoi(strings.TrimSpace(ev.Attributes[AttrExitCode])); err == nil {
		x.Code = c
	} else if x.Signal == "" {
		return Exit{}, false
	}
	return x, true
}

// ExternalRunIDs returns the swarmwatch.run.id values a session's runs
// provide (the run:<id> keys), in key order.
func ExternalRunIDs(res Result) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range res.Links {
		if l.Role != model.LinkProvides || !strings.HasPrefix(l.Key, KeyRun) {
			continue
		}
		id := strings.TrimPrefix(l.Key, KeyRun)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// ApplyExit closes the work a wrapped process left open when it exited:
// open runs become done (exit 0) or error (non-zero status, signal), and
// their open turns end as abandoned or error with error.type exit_<code> /
// signal_<name>. Finished runs and turns keep what their own records say.
// Nothing changes when any record of the session is later than the exit
// (another process resumed the session). It is a pure function of res and
// x, so assembly stays deterministic.
func ApplyExit(res *Result, x Exit) {
	if x.Time.IsZero() {
		return
	}
	limit := x.Time.Add(exitGrace)
	for _, r := range res.Runs {
		if r.End.After(limit) {
			return
		}
	}
	status := model.RunDone
	outcome := model.OutcomeAbandoned
	errType := ""
	if x.Failed() {
		status, outcome, errType = model.RunError, model.OutcomeError, x.ErrorType()
	}
	closed := map[string]bool{}
	for i := range res.Runs {
		r := &res.Runs[i]
		if r.Status != model.RunOpen {
			continue
		}
		r.Status = status
		closed[r.ID] = true
	}
	for i := range res.Turns {
		t := &res.Turns[i]
		if !t.Open || !closed[t.RunID] {
			continue
		}
		t.Open = false
		t.Outcome = outcome
		if errType != "" && t.ErrorType == "" {
			t.ErrorType = errType
		}
		if t.End.IsZero() || t.End.Before(t.Start) {
			t.End = x.Time
		}
	}
	for i := range res.States {
		s := &res.States[i]
		if closed[s.RunID] {
			s.Status = status
			s.OpenTurns = 0
		}
	}
}
