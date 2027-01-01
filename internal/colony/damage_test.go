package colony_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// KV cache on gpu-a: 0.5 for the first hour, 0.97 the second (band max 0.9).
// Turns on gpu-a: 1 of 4 failed in band, 3 of 4 out: ratio 3. Proposals of
// the gpu-a run: none revised in band, 1 of 2 out.
func TestDelayedDamage(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	m := time.Minute
	var pts []model.MetricPoint
	for i := range 24 {
		v := 0.5
		if i >= 12 {
			v = 0.97
		}
		pts = append(pts, model.MetricPoint{Name: "vllm:kv_cache_usage_perc", Runtime: "vllm", Time: at(time.Duration(i) * 5 * m), Value: v,
			Labels: map[string]string{"endpoint": "gpu-a"}})
	}
	if _, err := st.WriteBatch(ctx, model.Batch{Metrics: pts}); err != nil {
		t.Fatal(err)
	}
	g := &graph{session: "chat-1"}
	g.run("r", "alice", at(0), at(2*time.Hour)).run("other", "bob", at(0), at(2*time.Hour))
	for i, start := range []time.Duration{10 * m, 20 * m, 30 * m, 40 * m, 70 * m, 80 * m, 90 * m, 100 * m} {
		out := model.OutcomeSuccess
		if i == 0 || i >= 5 {
			out = model.OutcomeError
		}
		g.turn(fmt.Sprintf("t%d", i), "r", out, at(start), at(start+m))
		g.turns[len(g.turns)-1].Endpoint = "gpu-a"
	}
	g.turn("t-other", "other", model.OutcomeError, at(80*m), at(81*m)) // another endpoint: not counted
	g.turns[len(g.turns)-1].Endpoint = "gpu-b"
	g.save(t, st)
	prop := func(id string, created time.Duration, revises int) store.LigusProposal {
		return store.LigusProposal{ID: id, WorkspaceID: "w", ChatID: "c", Kind: "fileDiff", Status: "open", RunID: "r", CreatedAt: at(created),
			Revises: revises}
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{Proposals: []store.LigusProposal{
		prop("p1", 15*m, 0), prop("p2", 25*m, 0), prop("p3", 75*m, 1), prop("p4", 85*m, 0)}}); err != nil {
		t.Fatal(err)
	}
	now := at(2 * time.Hour)
	rep, err := newService(t, st, now).Damage(ctx, now, 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rep.Rows {
		if r.Band != "kv-cache" {
			continue
		}
		found = true
		if r.In.Turns != 4 || r.Out.Turns != 4 || r.In.FailureRate != 0.25 || r.Out.FailureRate != 0.75 || r.FailureRatio != 3 ||
			r.In.Proposals != 2 || r.Out.Proposals != 2 || r.In.ReviseRate != 0 || r.Out.ReviseRate != 0.5 || r.ReviseRatio != -1 {
			t.Errorf("kv %+v", r)
		}
	}
	if !found {
		t.Fatalf("rows %+v", rep.Rows)
	}
}
