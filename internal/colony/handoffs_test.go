package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

func TestHandoffMatrix(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	g := &graph{session: "chat-1"}
	g.run("alice-1", "alice", at(4*time.Hour), at(5*time.Hour)).run("bob-1", "bob", at(5*time.Hour), at(6*time.Hour))
	g.run("alice-2", "alice", at(5*time.Hour), at(6*time.Hour)).run("bob-2", "bob", at(6*time.Hour), at(7*time.Hour))
	g.turn("a1", "alice-1", model.OutcomeSuccess, at(4*time.Hour), at(5*time.Hour))
	g.turn("b1", "bob-1", model.OutcomeError, at(5*time.Hour+30*time.Second), at(5*time.Hour+time.Minute))
	g.turn("a2", "alice-2", model.OutcomeError, at(5*time.Hour), at(6*time.Hour))
	g.turn("b2", "bob-2", model.OutcomeSuccess, at(6*time.Hour+10*time.Minute), at(6*time.Hour+20*time.Minute))
	g.edge("alice-1", "bob-1", model.EdgeHandoff, at(5*time.Hour), at(5*time.Hour+30*time.Second))
	g.edge("alice-2", "bob-2", model.EdgeHandoff, at(6*time.Hour), at(6*time.Hour+10*time.Minute))
	g.save(t, st)
	if _, err := st.AppendLedger(ctx, []model.CostRecord{
		{ID: "c1", SubjectKind: "turn", SubjectID: "b1", TurnID: "b1", BillingModel: model.BillingMetered, AmountUSD: 0.3,
			Start: at(5 * time.Hour), End: at(5*time.Hour + time.Minute), LedgerKey: "k1"},
		{ID: "c2", SubjectKind: "turn", SubjectID: "b2", TurnID: "b2", BillingModel: model.BillingMetered, AmountUSD: 0.1,
			Start: at(6 * time.Hour), End: at(6*time.Hour + time.Minute), LedgerKey: "k2"},
	}); err != nil {
		t.Fatal(err)
	}
	svc := newService(t, st, at(8*time.Hour))
	rep, err := svc.Handoffs(ctx, at(8*time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Cells) != 1 {
		t.Fatalf("cells %+v", rep.Cells)
	}
	c := rep.Cells[0]
	if c.From != "alice" || c.To != "bob" || c.Count != 2 || c.UpstreamKnown != 2 || c.UpstreamSuccess != 0.5 ||
		c.DownstreamKnown != 2 || c.DownstreamSuccess != 0.5 || !near(c.AddedCostUSD, 0.4) || !near(c.MeanAddedCostUSD, 0.2) ||
		c.MedianWaitMS != 30_000 {
		t.Errorf("cell %+v", c)
	}
}
