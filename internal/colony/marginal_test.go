package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// $1 at 0, 30, 60, 95 and 110 m; output at 20 and 50 m; tail 30 m.
// Whole run: 2 / $5 = 0.4. Tail (90-120 m): $2, no output: 0 < 0.5.
// Last gain at 50 m: 70 m and $3 since.
func TestRunCurve(t *testing.T) {
	m := time.Minute
	spends := []colony.Spend{{at(0), 1}, {at(30 * m), 1}, {at(60 * m), 1}, {at(95 * m), 1}, {at(110 * m), 1}}
	gains := []colony.Gain{{at(20 * m), 1}, {at(50 * m), 1}}
	v := colony.RunCurve(gains, spends, at(0), at(120*m), 30*m, 0.5)
	if v.CostUSD != 5 || v.Output != 2 || !near(v.Rate, 0.4) || v.TailRate != 0 || !v.Flagged || !v.LastGain.Equal(at(50*m)) ||
		v.SinceGainMS != (70*m).Milliseconds() || v.SpentSince != 3 || len(v.Curve) != 7 {
		t.Errorf("curve %+v", v)
	}
	last := v.Curve[len(v.Curve)-1]
	if last.Cost != 5 || last.Output != 2 {
		t.Errorf("last point %+v", last)
	}
	// Still producing in the tail: 1 unit / $1 ≥ 0.5.
	v = colony.RunCurve(append(gains, colony.Gain{at(100 * m), 1}), spends, at(0), at(120*m), 30*m, 0.5)
	if v.Flagged || v.TailRate != 0.5 {
		t.Errorf("productive tail %+v", v)
	}
}

func TestMarginalFromStore(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	m := time.Minute
	g := &graph{session: "chat-1"}
	g.run("long", "alice", at(0), at(120*m)).run("short", "bob", at(0), at(10*m))
	g.runs[0].Status = model.RunOpen
	g.save(t, st)
	var rows []model.CostRecord
	for i, tm := range []time.Duration{0, 30 * m, 60 * m, 95 * m, 110 * m} {
		rows = append(rows, model.CostRecord{ID: "l" + string(rune('a'+i)), LedgerKey: "l" + string(rune('a'+i)), SubjectKind: "turn",
			SubjectID: "t", RunID: "long", BillingModel: model.BillingSubscription, APIEquivUSD: 1, Start: at(tm), End: at(tm)})
	}
	rows = append(rows, model.CostRecord{ID: "s", LedgerKey: "s", SubjectKind: "turn", SubjectID: "t2", RunID: "short",
		BillingModel: model.BillingMetered, AmountUSD: 1, APIEquivUSD: 1, Start: at(5 * m), End: at(5 * m)})
	if _, err := st.AppendLedger(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{Proposals: []store.LigusProposal{
		{ID: "p1", WorkspaceID: "w", ChatID: "c", Kind: "fileDiff", Status: "approved", RunID: "long", CreatedAt: at(0), DecidedAt: at(20 * m)},
		{ID: "p2", WorkspaceID: "w", ChatID: "c", Kind: "fileDiff", Status: "approved", RunID: "long", CreatedAt: at(0), DecidedAt: at(50 * m)},
		{ID: "p3", WorkspaceID: "w", ChatID: "c", Kind: "fileDiff", Status: "applied", RunID: "short", CreatedAt: at(0), DecidedAt: at(8 * m)},
		{ID: "p4", WorkspaceID: "w", ChatID: "c", Kind: "fileDiff", Status: "applied", RunID: "short", CreatedAt: at(0), DecidedAt: at(9 * m)},
	}}); err != nil {
		t.Fatal(err)
	}
	now := at(120 * m)
	svc := newService(t, st, now)
	rep, err := svc.MarginalValue(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Colony "any": 4 outputs / $6.
	if !near(rep.ColonyRates["any"], 4.0/6) || len(rep.Runs) != 1 || rep.Runs[0].RunID != "long" || !rep.Runs[0].Flagged {
		t.Fatalf("report %+v", rep)
	}
	obs, err := svc.Observe(ctx, alert.Rule{Name: "p", Kind: alert.KindMarginal, Window: alert.Duration{Duration: 24 * time.Hour}, Threshold: 1}, now)
	if err != nil || len(obs) != 1 || !obs[0].Active {
		t.Fatalf("alert %+v %v", obs, err)
	}
}
