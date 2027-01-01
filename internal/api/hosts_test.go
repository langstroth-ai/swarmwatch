package api_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// agentTurn is one finished turn (an invoke_agent span with one model call)
// of a session, sent from host (resource host.name, folded into the
// attributes by normalisation).
func agentTurn(runtime, session, trace, host string, at time.Time) []model.Span {
	attrs := func(extra map[string]string) map[string]string {
		a := map[string]string{}
		if host != "" {
			a["host.name"] = host
		}
		for k, v := range extra {
			a[k] = v
		}
		return a
	}
	return []model.Span{
		{TraceID: trace, SpanID: trace + "a1", Name: "invoke_agent", Kind: model.KindInvokeAgent, Runtime: runtime, SessionID: session,
			Start: at, End: at.Add(10 * time.Second), Outcome: model.OutcomeSuccess, Attributes: attrs(nil)},
		{TraceID: trace, SpanID: "c1", ParentSpanID: trace + "a1", Name: "chat", Kind: model.KindChat, Runtime: runtime, SessionID: session,
			Model: "gpt-oss-20b", Start: at.Add(time.Second), End: at.Add(5 * time.Second),
			Usage:      model.Usage{InputTokens: 100, OutputTokens: 20, Reported: true},
			Attributes: attrs(map[string]string{"server.address": "127.0.0.1", "server.port": "8081"})},
	}
}

func hostServer(t *testing.T, eps []api.EndpointInfo) (*httptest.Server, time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)
	now := time.Now().UTC().Truncate(time.Second)
	var b model.Batch
	b.Spans = append(b.Spans, agentTurn("codex", "s-home", "t1", "home-server", now.Add(-30*time.Minute))...)
	b.Spans = append(b.Spans, agentTurn("claude-code", "s-mac", "t2", "owner-mbp.local", now.Add(-20*time.Minute))...)
	b.Spans = append(b.Spans, agentTurn("helm-test-agent", "helm-test-x", "t3", "", now.Add(-10*time.Minute))...)
	if err := p.Write(ctx, b); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&api.Server{Store: st, Version: "test", Endpoints: eps}).Handler())
	t.Cleanup(srv.Close)
	return srv, now
}

func TestRunsCarryHostAndFilter(t *testing.T) {
	srv, _ := hostServer(t, nil)
	var list struct{ Runs []store.RunSummary }
	if code := get(t, srv, "/api/v1/runs?roots=1", &list); code != 200 || len(list.Runs) != 3 {
		t.Fatalf("list: %d %+v", code, list.Runs)
	}
	byRuntime := map[string]store.RunSummary{}
	for _, r := range list.Runs {
		byRuntime[r.Runtime] = r
	}
	if r := byRuntime["codex"]; r.Host != "home-server" || len(r.Hosts) != 1 || r.Hosts[0] != "home-server" || r.Test {
		t.Errorf("codex run host: %+v", r)
	}
	if r := byRuntime["helm-test-agent"]; !r.Test || r.Host != "" {
		t.Errorf("helm test run: %+v", r)
	}
	// Test runs stay queryable, and are hidden on request.
	list.Runs = nil
	if code := get(t, srv, "/api/v1/runs?roots=1&tests=0", &list); code != 200 || len(list.Runs) != 2 {
		t.Fatalf("tests=0: %d %d runs", code, len(list.Runs))
	}
	for _, r := range list.Runs {
		if r.Test {
			t.Errorf("tests=0 kept %+v", r)
		}
	}
	list.Runs = nil
	if code := get(t, srv, "/api/v1/runs?roots=1&host=home-server", &list); code != 200 || len(list.Runs) != 1 ||
		list.Runs[0].Runtime != "codex" {
		t.Fatalf("host filter: %d %+v", code, list.Runs)
	}
	var turns struct{ Turns []model.Turn }
	if code := get(t, srv, "/api/v1/turns?host=owner-mbp.local", &turns); code != 200 || len(turns.Turns) != 1 ||
		turns.Turns[0].Host != "owner-mbp.local" || turns.Turns[0].Runtime != "claude-code" {
		t.Fatalf("turn host filter: %d %+v", code, turns.Turns)
	}
	var run model.Run
	if code := get(t, srv, "/api/v1/runs/"+byRuntime["codex"].ID, &run); code != 200 || run.Host != "home-server" {
		t.Errorf("run detail host: %d %+v", code, run)
	}
}

func TestHostsFromRunsAndEndpoints(t *testing.T) {
	eps := api.EndpointCatalog([]scrape.Target{
		{Name: "home-gptoss", URL: "http://home-server.tailnet.example:8081/metrics", Profile: "llamacpp"},
		{Name: "local", URL: "http://127.0.0.1:8080/metrics", Profile: "llamacpp"},
	}, "owner-mbp")
	srv, _ := hostServer(t, eps)
	var resp struct{ Hosts []api.HostView }
	if code := get(t, srv, "/api/v1/hosts", &resp); code != 200 {
		t.Fatalf("hosts: %d", code)
	}
	by := map[string]api.HostView{}
	for _, h := range resp.Hosts {
		by[h.Host] = h
	}
	if len(resp.Hosts) != 2 {
		t.Fatalf("want 2 hosts (helm test run names none), got %+v", resp.Hosts)
	}
	home := by["home-server"]
	if home.Known || home.RunCount != 1 || len(home.Runs) != 1 || home.Runs[0].Runtime != "codex" || home.Turns24h != 1 ||
		len(home.Endpoints) != 1 || home.Endpoints[0] != "home-gptoss" || home.LastRun.IsZero() {
		t.Errorf("home server: %+v", home)
	}
	// The loopback endpoint is on this server's machine, matched by short name.
	if mac := by["owner-mbp.local"]; len(mac.Endpoints) != 1 || mac.Endpoints[0] != "local" || mac.RunCount != 1 {
		t.Errorf("mac: %+v", mac)
	}
}

func TestBuildHostsFoldsHeartbeatIDIntoName(t *testing.T) {
	now := time.Now()
	tr := model.Turn{ID: "t", RunID: "r", Runtime: "ligus", HostID: "w-3", Host: "gpu-box", Start: now}
	hs := api.BuildHosts(api.HostsInput{Now: now, Live: []model.HostLiveness{{HostID: "w-3", LastSeen: now}}, Turns: []model.Turn{tr},
		Runs: []model.Run{{ID: "r", Runtime: "ligus", Host: "GPU-BOX", Start: now}}})
	if len(hs) != 1 || hs[0].Host != "gpu-box" || hs[0].HostID != "w-3" || !hs[0].Known || !hs[0].Online || hs[0].RunCount != 1 {
		t.Fatalf("hosts: %+v", hs)
	}
}

func TestEndpointCatalog(t *testing.T) {
	eps := api.EndpointCatalog([]scrape.Target{
		{Name: "a", URL: "http://10.0.0.5:8081/metrics", Host: "home", Aliases: []string{"gpu-server"}},
		{Name: "b", URL: "http://localhost:9000/metrics"},
	}, "self")
	if a := eps[0]; a.Host != "home" || len(a.Aliases) != 3 || a.Aliases[0] != "10.0.0.5:8081" || a.Aliases[1] != "10.0.0.5" ||
		a.Aliases[2] != "gpu-server" {
		t.Errorf("a: %+v", a)
	}
	if b := eps[1]; b.Host != "self" {
		t.Errorf("b: %+v", b)
	}
}
