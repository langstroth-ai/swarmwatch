package api_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/ligus"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func TestBuildLeaderboard(t *testing.T) {
	ok1 := turn("coder", model.OutcomeSuccess, time.Hour)
	ok1.QueueMS, ok1.ToolCalls, ok1.Usage.CostUSD = i64(100), 4, 0.5
	ok2 := turn("coder", model.OutcomeSuccess, 2*time.Hour)
	ok2.QueueMS, ok2.Usage.CostUSD = i64(300), 0.25
	bad := turn("coder", model.OutcomeError, 3*time.Hour)
	bad.Usage.CostUSD = 0.25
	open := turn("coder", "", 0)
	open.Open = true
	other := turn("reviewer", model.OutcomeEmpty, time.Hour)
	turns := []model.Turn{ok1, ok2, bad, open, other}
	acc := []claims.Accuracy{{Agent: "coder", Verified: 1, Contradicted: 1, Rate: 0.5}}
	props := []api.ProposalStatsRow{{ProposalStats: ligus.ProposalStats{AgentID: "ag1", Proposals: 2, Approved: 1}, AgentName: "coder"}}

	rows := api.BuildLeaderboard(turns, nil, "runtime_estimate", acc, props)
	if len(rows) != 2 || rows[0].Agent != "coder (claude-code)" || rows[0].Name != "coder" {
		t.Fatalf("rows: %+v", rows)
	}
	c := rows[0]
	if c.Turns != 4 || c.Open != 1 || c.Outcomes["success"] != 2 || c.Outcomes["error"] != 1 {
		t.Errorf("counts: %+v", c)
	}
	if c.SuccessRate < 0.666 || c.SuccessRate > 0.667 || c.ToolsPerTurn != 1 {
		t.Errorf("rates: %+v", c)
	}
	if c.Queue.N != 2 || c.Queue.P50 != 100 || c.Queue.P95 != 300 {
		t.Errorf("queue: %+v", c.Queue)
	}
	if c.CostUSD != 1.0 || c.CostPerSuccessUSD != 0.5 {
		t.Errorf("cost: %v %v", c.CostUSD, c.CostPerSuccessUSD)
	}
	if c.ClaimAccuracy == nil || c.ClaimAccuracy.Rate != 0.5 || c.Proposals == nil || c.Proposals.Approved != 1 {
		t.Errorf("joins: %+v %+v", c.ClaimAccuracy, c.Proposals)
	}
	if r := rows[1]; r.SuccessRate != 0 || r.FailureRate != 1 || r.CostPerSuccessUSD != 0 {
		t.Errorf("reviewer: %+v", r)
	}
	// Ledger cost replaces the runtime estimate.
	rows = api.BuildLeaderboard(turns, map[string]float64{"coder (claude-code)": 4}, "ledger", nil, nil)
	if rows[0].CostUSD != 4 || rows[0].CostPerSuccessUSD != 2 {
		t.Errorf("ledger cost: %+v", rows[0])
	}
}

func TestAgentsEndpoint(t *testing.T) {
	srv, st, _ := costServer(t)
	turns, _ := st.Turns(context.Background(), store.TurnFilter{Limit: 1})
	at := turns[0].Start.Add(time.Minute).UTC().Format(time.RFC3339)
	var lb api.Leaderboard
	if code := get(t, srv, "/api/v1/agents?window=30d&at="+at, &lb); code != 200 {
		t.Fatalf("code %d", code)
	}
	if lb.CostSource != "ledger" || len(lb.Agents) == 0 {
		t.Fatalf("leaderboard: %+v", lb)
	}
	total := 0
	for _, a := range lb.Agents {
		total += a.Turns
	}
	if total == 0 {
		t.Errorf("no turns counted: %+v", lb.Agents)
	}
}

func TestBuildEndpointsLlama(t *testing.T) {
	f, err := os.Open(testfixtures.Path("llamacpp", "metrics-4slot.prom"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pts, err := scrape.Parse(f, "llamacpp", "gpu-a", t0)
	if err != nil {
		t.Fatal(err)
	}
	sf, err := os.Open(testfixtures.Path("llamacpp", "slots-4slot.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	slots, err := scrape.ParseSlots(sf)
	if err != nil {
		t.Fatal(err)
	}
	pts = append(pts, scrape.SlotPoints(slots, "gpu-a", t0)...)
	pts = append(pts, model.MetricPoint{Name: "up", Runtime: "llamacpp", Time: t0, Value: 1, Labels: map[string]string{"endpoint": "gpu-a"}})
	tr := turn("coder", model.OutcomeSuccess, time.Minute)
	tr.Endpoint, tr.QueueMS = "gpu-a", i64(2500)
	lost := turn("coder", model.OutcomeSuccess, time.Minute)
	lost.Endpoint = "gpu-b"
	eps := api.BuildEndpoints(pts, []model.Turn{tr, lost})
	if len(eps) != 2 {
		t.Fatalf("endpoints: %+v", eps)
	}
	a := eps[0]
	if a.Endpoint != "gpu-a" || a.Up != 1 || a.Llama == nil || a.Llama.TotalSlots != 4 || len(a.Series) != 1 {
		t.Fatalf("gpu-a: %+v", a)
	}
	if a.Latest.SlotsTotal != 4 || a.Latest.Running < 0 || a.Latest.Waiting < 0 {
		t.Errorf("latest: %+v", a.Latest)
	}
	if len(a.Turns) != 1 || a.Queue.P50 != 2500 {
		t.Errorf("overlay: %+v %+v", a.Turns, a.Queue)
	}
	if b := eps[1]; b.Endpoint != "gpu-b" || b.Profile != "unscraped" || b.Up != -1 || len(b.Turns) != 1 {
		t.Errorf("unscraped: %+v", b)
	}
}

func TestBuildHosts(t *testing.T) {
	live := []model.HostLiveness{
		{HostID: "desk", LastSeen: t0},
		{HostID: "server", LastSeen: t0.Add(-time.Hour)},
		{HostID: "edge", LastSeen: t0.Add(-time.Second), OfflineAt: t0},
	}
	tr := turn("coder", model.OutcomeSuccess, time.Minute)
	tr.HostID = "desk"
	open := turn("reviewer", "", 0)
	open.Open, open.HostID = true, "server"
	hs := api.BuildHosts(api.HostsInput{Now: t0, Live: live, Ligus: []store.LigusHost{{ID: "desk", Kind: "device"}},
		Turns: []model.Turn{tr}, Open: []model.Turn{open}, Stalls: []model.Stall{{Reason: model.StallHostOffline, HostID: "server"}}})
	if len(hs) != 3 || hs[0].HostID != "edge" || hs[0].Online || hs[1].HostID != "server" || hs[1].Online || !hs[2].Online {
		t.Fatalf("hosts: %+v", hs)
	}
	if hs[1].OpenTurns != 1 || hs[1].Stalled != 1 || hs[2].Kind != "device" || hs[2].Turns24h != 1 || hs[2].Agents[0] != "coder (claude-code)" {
		t.Errorf("details: %+v", hs)
	}
}

func TestInferenceAndHostsEndpoints(t *testing.T) {
	srv, _, _ := costServer(t)
	var inf api.InferenceView
	if code := get(t, srv, "/api/v1/inference?window=2h", &inf); code != 200 || inf.Endpoints == nil {
		t.Fatalf("inference: %d %+v", code, inf)
	}
	var hosts struct{ Hosts []api.HostView }
	if code := get(t, srv, "/api/v1/hosts", &hosts); code != 200 {
		t.Fatalf("hosts: %d", code)
	}
	if code := get(t, srv, "/api/v1/inference?window=200d", nil); code != 400 {
		t.Errorf("window bound: %d", code)
	}
}
