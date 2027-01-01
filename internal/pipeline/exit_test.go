package pipeline_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// A wrapped Codex session whose turn never completes (the websocket
// transport failed without an error event), and the exit record
// `swarmwatch wrap` sends when the process exits 1.
func codexOpenTurn(at time.Time) model.Batch {
	return model.Batch{Events: []model.Event{{Name: rungraph.EventTurnTriggered, Runtime: model.RuntimeCodex, SessionID: "conv-1", Time: at,
		Attributes: map[string]string{rungraph.AttrRunID: "wrap_x1", rungraph.AttrTurnID: "t-1"}}}}
}

func wrapExit(at time.Time, attrs map[string]string) model.Batch {
	a := map[string]string{rungraph.AttrRunID: "wrap_x1", rungraph.AttrWrapRT: "codex"}
	for k, v := range attrs {
		a[k] = v
	}
	return model.Batch{Events: []model.Event{{Name: rungraph.EventRunExited, Runtime: model.RuntimeWrap, SessionID: "wrap_x1", Time: at, Attributes: a}}}
}

func TestWrapExitClosesOpenRun(t *testing.T) {
	ctx := context.Background()
	for _, order := range []string{"exit after", "exit first"} {
		t.Run(order, func(t *testing.T) {
			p, st := newPipeline(t)
			if order == "exit after" {
				write(t, p, codexOpenTurn(sec(1)))
				if r := runOf(t, st, model.RuntimeCodex, "conv-1", ""); r.Status != model.RunOpen {
					t.Fatalf("before exit: %s", r.Status)
				}
				write(t, p, wrapExit(sec(5), map[string]string{rungraph.AttrExitCode: "1"}))
			} else {
				write(t, p, wrapExit(sec(5), map[string]string{rungraph.AttrExitCode: "1"}))
				write(t, p, codexOpenTurn(sec(1)))
			}
			r := runOf(t, st, model.RuntimeCodex, "conv-1", "")
			if r.Status != model.RunError {
				t.Fatalf("run status %s, want error", r.Status)
			}
			ts, err := st.Turns(ctx, store.TurnFilter{RunID: r.ID})
			if err != nil || len(ts) != 1 {
				t.Fatalf("turns %+v %v", ts, err)
			}
			if ts[0].Open || ts[0].Outcome != model.OutcomeError || ts[0].ErrorType != "exit_1" {
				t.Errorf("turn %+v", ts[0])
			}
			// The exit record is not a run of its own.
			if rs := roots(t, st); len(rs) != 1 {
				t.Errorf("roots %+v", rs)
			}
			if p.Now = func() time.Time { return sec(3600) }; p.EvaluateStalls(ctx) != nil {
				t.Fatal("evaluate")
			}
			if ss, _ := st.Stalls(ctx, store.StallFilter{}); len(ss) != 0 {
				t.Errorf("stalls after exit: %+v", ss)
			}
		})
	}
}

func TestWrapExitCleanAndResumed(t *testing.T) {
	p, st := newPipeline(t)
	write(t, p, codexOpenTurn(sec(1)))
	write(t, p, wrapExit(sec(2), map[string]string{rungraph.AttrExitCode: "0"}))
	if r := runOf(t, st, model.RuntimeCodex, "conv-1", ""); r.Status != model.RunDone {
		t.Fatalf("clean exit: %s", r.Status)
	}
	// The session goes on in another process after the exit: the exit no
	// longer describes it.
	write(t, p, model.Batch{Events: []model.Event{{Name: rungraph.EventTurnTriggered, Runtime: model.RuntimeCodex, SessionID: "conv-1",
		Time: sec(60), Attributes: map[string]string{rungraph.AttrTurnID: "t-2"}}}})
	if r := runOf(t, st, model.RuntimeCodex, "conv-1", ""); r.Status != model.RunOpen {
		t.Fatalf("resumed session: %s", r.Status)
	}
}
