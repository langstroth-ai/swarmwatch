package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
)

func TestInferStigmergyPure(t *testing.T) {
	m := time.Minute
	touches := []colony.Touch{
		{RunID: "a1", Agent: "alice", Key: "f1", Time: at(0)},
		{RunID: "a1", Agent: "alice", Key: "f2", Time: at(m)},
		{RunID: "b1", Agent: "bob", Key: "f1", Time: at(10 * m)},   // 10 m after alice: edge
		{RunID: "b1", Agent: "bob", Key: "f2", Time: at(20 * m)},   // second shared file
		{RunID: "c1", Agent: "carol", Key: "f1", Time: at(50 * m)}, // 40 m after bob: too late
		{RunID: "a2", Agent: "alice", Key: "f3", Time: at(60 * m)},
		{RunID: "d1", Agent: "dave", Key: "f3", Time: at(61 * m)},  // explicit hand-off exists: no inference
		{RunID: "a3", Agent: "alice", Key: "f3", Time: at(62 * m)}, // same agent as a2, but follows dave: edge d1→a3
	}
	linked := map[[2]string]bool{{"a2", "d1"}: true}
	got := colony.InferStigmergy(touches, linked, 30*m)
	if len(got) != 2 {
		t.Fatalf("edges %+v", got)
	}
	ab, da := got[0], got[1]
	if ab.From != "a1" || ab.To != "b1" || ab.Files != 2 || !near(ab.Confidence, 0.75) || ab.Kind != model.EdgeStigmergy ||
		ab.Evidence != model.EvidenceInferred || !ab.ReadyAt.Equal(at(0)) || !ab.ClaimedAt.Equal(at(10*m)) || ab.WaitMS != 600_000 {
		t.Errorf("alice→bob %+v", ab)
	}
	if da.From != "d1" || da.To != "a3" || da.Files != 1 || !near(da.Confidence, 0.5) {
		t.Errorf("dave→alice %+v", da)
	}
}

// Through the pipeline: a raw path sent as a file key is re-keyed before
// storage (DB grep), and the stored keys still join.
func TestStigmergyFromStoreNeverStoresPaths(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	g := &graph{session: "chat-1"}
	g.run("r-a", "alice", at(0), at(time.Hour)).run("r-b", "bob", at(0), at(time.Hour))
	g.turn("ta", "r-a", model.OutcomeSuccess, at(0), at(time.Minute))
	g.turn("tb", "r-b", model.OutcomeSuccess, at(5*time.Minute), at(6*time.Minute))
	g.save(t, st)
	const canary = "secret-repo/internal/payroll.go"
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)
	touch := func(turn string, tm time.Time) model.Event {
		return model.Event{Name: colony.EventTouch, Runtime: "custom", Time: tm, SessionID: "s-touch",
			Attributes: map[string]string{"swarmwatch.turn.id": turn, colony.AttrFileKey: canary}}
	}
	if err := p.Write(ctx, model.Batch{Events: []model.Event{touch("ta", at(time.Minute)), touch("tb", at(6*time.Minute))}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM events WHERE attrs LIKE '%payroll%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("raw path stored: %d %v", n, err)
	}
	rep, err := newService(t, st, at(time.Hour)).Stigmergy(ctx, at(time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Touches != 2 || len(rep.Edges) != 1 || rep.Edges[0].FromAgent != "alice" || rep.Edges[0].ToAgent != "bob" {
		t.Fatalf("report %+v", rep)
	}
}
