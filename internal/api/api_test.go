package api_test

import (
	"context"
	"encoding/json"
	"net/http"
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

func get(t *testing.T, srv *httptest.Server, path string, v any) int {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if v != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func TestRunsAndTree(t *testing.T) {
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
	srv := httptest.NewServer((&api.Server{Store: st, Version: "test"}).Handler())
	defer srv.Close()

	var list struct{ Runs []store.RunSummary }
	if code := get(t, srv, "/api/v1/runs?roots=1", &list); code != 200 || len(list.Runs) != 1 {
		t.Fatalf("list: %d %+v", code, list)
	}
	root := list.Runs[0]
	if root.Descendants != 2 || root.TreeUsage.CostUSD <= root.Usage.CostUSD {
		t.Errorf("root roll-up: %+v", root)
	}
	if root.Health == nil || len(root.Health.Cells) != 3 || root.Health.Cells[0] != root.Status ||
		root.Health.Counts[model.RunDone] != 3 {
		t.Errorf("root health: %+v", root.Health)
	}
	if len(root.Subagents) != 1 || root.Subagents[0].Count != 2 || root.Subagents[0].Name == "" {
		t.Errorf("root subagents: %+v", root.Subagents)
	}
	var tree store.Tree
	if code := get(t, srv, "/api/v1/runs/"+root.ID+"/tree", &tree); code != 200 || len(tree.Runs) != 3 || len(tree.Edges) != 2 {
		t.Fatalf("tree: %d runs=%d edges=%d", code, len(tree.Runs), len(tree.Edges))
	}
	if code := get(t, srv, "/api/v1/runs/nope", nil); code != 404 {
		t.Errorf("missing run: %d", code)
	}
	if code := get(t, srv, "/api/v1/nope", nil); code != 404 {
		t.Errorf("unknown endpoint: %d", code)
	}
	if code := get(t, srv, "/", nil); code != 200 {
		t.Errorf("ui fallback: %d", code)
	}
}
