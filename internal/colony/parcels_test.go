package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Two hand-offs alice → bob. The first carries a parcel: bob's first turn
// uses 1000 tokens and 1 tool call; without it, 4000 tokens and 5 calls.
func TestParcels(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	h, m := time.Hour, time.Minute
	g := &graph{session: "chat-1"}
	g.run("a1", "alice", at(0), at(h)).run("b1", "bob", at(h), at(2*h)).run("a2", "alice", at(2*h), at(3*h)).run("b2", "bob", at(3*h), at(4*h))
	g.turn("ta1", "a1", model.OutcomeSuccess, at(0), at(h))
	g.turn("tb1", "b1", model.OutcomeSuccess, at(h+m), at(h+3*m))
	g.turn("ta2", "a2", model.OutcomeSuccess, at(2*h), at(3*h))
	g.turn("tb2", "b2", model.OutcomeSuccess, at(3*h+m), at(3*h+5*m))
	g.turns[1].Usage, g.turns[1].ToolCalls = model.Usage{InputTokens: 900, OutputTokens: 100}, 1
	g.turns[3].Usage, g.turns[3].ToolCalls = model.Usage{InputTokens: 3800, OutputTokens: 200}, 5
	g.edge("a1", "b1", model.EdgeHandoff, at(h), at(h+m)).edge("a2", "b2", model.EdgeHandoff, at(3*h), at(3*h+m))
	g.save(t, st)
	if _, err := st.WriteBatch(ctx, model.Batch{Events: []model.Event{ev("swarmwatch.turn.completed", at(h),
		map[string]string{"swarmwatch.turn.id": "ta1", colony.AttrHandoffParcel: "true"})}}); err != nil {
		t.Fatal(err)
	}
	now := at(5 * h)
	rep, err := newService(t, st, now).Parcels(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	without, with := rep.Groups[0], rep.Groups[1]
	if with.Handoffs != 1 || with.MeanTokens != 1000 || with.MeanTools != 1 || with.MeanMS != float64((2*m).Milliseconds()) {
		t.Errorf("with %+v", with)
	}
	if without.Handoffs != 1 || without.MeanTokens != 4000 || without.MeanTools != 5 || without.MeanMS != float64((4*m).Milliseconds()) {
		t.Errorf("without %+v", without)
	}
}
