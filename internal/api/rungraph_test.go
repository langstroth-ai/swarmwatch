package api_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func TestRunGraphEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := pipeline.New(st, redact.Policy{}, nil)
	if err := ingest.ReplayFile(ctx, testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents), p); err != nil {
		t.Fatal(err)
	}
	if err := p.EvaluateStalls(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&api.Server{Store: st, Version: "test"}).Handler())
	defer srv.Close()

	var list struct{ Runs []store.RunSummary }
	get(t, srv, "/api/v1/runs?roots=1", &list)
	root := list.Runs[0]

	var g api.RunGraph
	if code := get(t, srv, "/api/v1/runs/"+root.ID+"/graph", &g); code != 200 {
		t.Fatalf("graph: %d", code)
	}
	if len(g.Runs) != 3 || len(g.Turns) != 3 || g.Metrics.Depth != 1 || g.Metrics.MaxFanOut != 2 || len(g.Metrics.CriticalPath) == 0 {
		t.Errorf("graph runs=%d turns=%d metrics=%+v", len(g.Runs), len(g.Turns), g.Metrics)
	}
	if len(g.Stalls) != 0 {
		t.Errorf("stalls %+v", g.Stalls)
	}
	var turns struct{ Turns []model.Turn }
	if code := get(t, srv, "/api/v1/runs/"+root.ID+"/turns", &turns); code != 200 || len(turns.Turns) != 1 || turns.Turns[0].Outcome != model.OutcomeSuccess {
		t.Errorf("run turns: %d %+v", code, turns)
	}
	if code := get(t, srv, "/api/v1/turns?agent=general-purpose&outcome=success&since=2026-11-13T00:00:00Z", &turns); code != 200 || len(turns.Turns) != 2 {
		t.Errorf("turn list: %d %d", code, len(turns.Turns))
	}
	if code := get(t, srv, "/api/v1/turns?open=1", &turns); code != 200 || len(turns.Turns) != 0 {
		t.Errorf("open turns: %d %d", code, len(turns.Turns))
	}
	if code := get(t, srv, "/api/v1/turns?since=yesterday", nil); code != 400 {
		t.Errorf("bad since: %d", code)
	}
	var stalls struct{ Stalls []model.Stall }
	if code := get(t, srv, "/api/v1/stalls", &stalls); code != 200 || stalls.Stalls == nil {
		t.Errorf("stalls: %d %+v", code, stalls)
	}
	if code := get(t, srv, "/api/v1/runs/nope/graph", nil); code != 404 {
		t.Errorf("missing graph: %d", code)
	}
	if code := get(t, srv, "/api/v1/runs/nope/turns", nil); code != 404 {
		t.Errorf("missing turns: %d", code)
	}
}
