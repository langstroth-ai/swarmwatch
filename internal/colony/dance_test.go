package colony_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

const day = 24 * time.Hour

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// Decay: weights halve every half-life; the score is Laplace-smoothed.
func TestDancePure(t *testing.T) {
	now := at(14 * day)
	obs := []colony.Observation{
		{Agent: "alice", Class: "triage", Kind: colony.ObsTurn, Success: 1, Weight: 1, Time: now},                   // w 1
		{Agent: "alice", Class: "triage", Kind: colony.ObsProposal, Success: 0, Weight: 1, Time: now.Add(-7 * day)}, // w 0.5
		{Agent: "alice", Class: "triage", Kind: colony.ObsProposal, Success: 1, Weight: 1, Time: at(0)},             // w 0.25
		{Agent: "bob", Class: "any", Kind: colony.ObsProposal, Success: 0, Weight: 1, Time: now, CostUSD: 2},
	}
	cells := colony.Dance(obs, colony.DanceOptions{Now: now, HalfLife: 7 * day})
	if len(cells) != 2 {
		t.Fatalf("cells %+v", cells)
	}
	a, b := cells[0], cells[1]
	// (1·1 + 0.5·0 + 0.25·1 + 1) / (1.75 + 2) = 2.25 / 3.75 = 0.6
	if !near(a.Score, 0.6) || !near(a.Weight, 1.75) || a.Outcomes != 3 || a.Successes != 2 || a.AcceptanceRate != 0.5 ||
		a.ByKind["turn"] != 1 || a.ByKind["proposal"] != 2 || !a.LastOutcome.Equal(now) {
		t.Errorf("alice %+v", a)
	}
	// (0 + 1) / (1 + 2)
	if !near(b.Score, 1.0/3) || b.AcceptanceRate != 0 || b.CostPerSuccess != -1 || b.CostUSD != 2 {
		t.Errorf("bob %+v", b)
	}
}

// End to end over the store: turn outcomes, decided proposals (one later
// reverted), task classes from turn events, ledger cost per success.
func TestDanceFloorFromStore(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	g := &graph{session: "chat-1"}
	g.run("r-alice", "alice", at(0), at(3*time.Hour)).run("r-bob", "bob", at(0), at(3*time.Hour))
	g.turn("t1", "r-alice", model.OutcomeSuccess, at(time.Hour), at(time.Hour+time.Minute))
	g.turn("t2", "r-alice", model.OutcomeError, at(2*time.Hour), at(2*time.Hour+time.Minute))
	g.turn("t3", "r-bob", model.OutcomeEmpty, at(time.Hour), at(time.Hour+time.Minute))
	g.save(t, st)
	// t1 is classed "triage"; t2 has no class (falls back to "any").
	if _, err := st.WriteBatch(ctx, model.Batch{Events: []model.Event{{Name: "swarmwatch.turn.completed", Runtime: "ligus",
		Time: at(time.Hour + time.Minute), SessionID: "chat-1",
		Attributes: map[string]string{"swarmwatch.turn.id": "t1", colony.AttrTaskClass: "triage"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{
		Agents: []store.LigusAgent{{ID: "ag-a", WorkspaceID: "ws", Name: "alice", RuntimeID: "claude-code"}},
		Proposals: []store.LigusProposal{
			{ID: "p1", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "approved", ProducingAgentID: "ag-a", RunID: "r-alice",
				CreatedAt: at(time.Hour), DecidedAt: at(2 * time.Hour)},
			{ID: "p2", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "applied", ProducingAgentID: "ag-a", RunID: "r-alice",
				CreatedAt: at(time.Hour), DecidedAt: at(2 * time.Hour)},
			{ID: "p3", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "open", ProducingAgentID: "ag-a", RunID: "r-alice",
				CreatedAt: at(time.Hour)}, // undecided: no outcome yet
		}}); err != nil {
		t.Fatal(err)
	}
	// p2 was reverted later: a failure.
	if err := st.AppendOutcomes(ctx, []store.Outcome{{ID: "o1", SubjectKind: "proposal", SubjectID: "p2", Kind: "revert",
		Success: false, Source: "live", Time: at(3 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendLedger(ctx, []model.CostRecord{{ID: "c1", SubjectKind: "turn", SubjectID: "t1", TurnID: "t1",
		BillingModel: model.BillingMetered, AmountUSD: 0.4, Start: at(time.Hour), End: at(time.Hour + time.Minute), LedgerKey: "k1"}}); err != nil {
		t.Fatal(err)
	}
	svc := newService(t, st, at(3*time.Hour))
	rep, err := svc.DanceFloor(ctx, at(3*time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]colony.DanceCell{}
	for _, c := range rep.Cells {
		by[c.Agent+"/"+c.TaskClass] = c
	}
	if len(by) != 3 {
		t.Fatalf("cells %+v", rep.Cells)
	}
	// Ages of at most 2 h against a 7 d half-life: weights ≈ 1, so check
	// counts exactly and scores loosely.
	tri := by["alice/triage"]
	if tri.Outcomes != 1 || tri.Successes != 1 || tri.CostUSD != 0.4 || tri.CostPerSuccess != 0.4 || math.Abs(tri.Score-2.0/3) > 1e-3 {
		t.Errorf("alice/triage %+v", tri)
	}
	// t2 error, p1 approved, p2 reverted: 1 of 3, acceptance 1/2.
	anyA := by["alice/any"]
	if anyA.Outcomes != 3 || anyA.Successes != 1 || anyA.AcceptanceRate != 0.5 || math.Abs(anyA.Score-2.0/5) > 1e-3 {
		t.Errorf("alice/any %+v", anyA)
	}
	if b := by["bob/any"]; b.Outcomes != 1 || b.Successes != 0 || b.AcceptanceRate != -1 {
		t.Errorf("bob/any %+v", b)
	}
	if rep.SelfReportsUsed {
		t.Error("self-reports are off by default")
	}
}

// Self-reports enter only when the cell is calibrated (30 outcomes) and the
// subject has no measured outcome, re-mapped through the reliability curve.
func TestCalibratedSelfReports(t *testing.T) {
	conf := 0.8
	rows := func(n int) []store.CalibrationRow {
		var out []store.CalibrationRow
		for i := range n {
			out = append(out, store.CalibrationRow{
				Report: store.SelfReport{ID: "r", SubjectKind: "turn", SubjectID: "old", Agent: "alice", Model: "m", TaskType: "triage",
					Confidence: &conf, Source: "live", Time: at(0)},
				// 3 of every 5 succeed: the 0.8 bin observes 0.6.
				Outcomes: []store.Outcome{{Kind: "ci", Success: i%5 < 3, Time: at(time.Hour)}},
			})
		}
		fresh := store.CalibrationRow{Report: store.SelfReport{ID: "new", SubjectKind: "turn", SubjectID: "t-new", Agent: "alice",
			Model: "m", TaskType: "triage", Confidence: &conf, Source: "live", Time: at(2 * time.Hour)}}
		measured := fresh
		measured.Report.SubjectID = "t-measured"
		return append(out, fresh, measured)
	}
	measured := map[string]bool{"t-measured": true}
	got := colony.CalibratedSelfReports(rows(30), measured, 30, 0.5, at(0))
	if len(got) != 1 || got[0].Subject != "t-new" || !near(got[0].Success, 0.6) || got[0].Weight != 0.5 || got[0].Class != "triage" {
		t.Fatalf("calibrated: %+v", got)
	}
	if got := colony.CalibratedSelfReports(rows(29), measured, 30, 0.5, at(0)); len(got) != 0 {
		t.Fatalf("29 outcomes is not calibrated: %+v", got)
	}
}
