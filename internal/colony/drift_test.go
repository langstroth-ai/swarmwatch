package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func TestDrift(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	d := 24 * time.Hour
	turn := func(id, agent, ws, host string, tm time.Time) store.LigusTurn {
		return store.LigusTurn{MessageID: id, SpanID: "s" + id, WorkspaceID: ws, ChatID: "c-" + ws, AgentName: agent, Role: "agent",
			MsgKind: "message", HostID: host, RunID: "r-" + agent, CreatedAt: tm}
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{
		Hosts: []store.LigusHost{{ID: "laptop", WorkspaceID: "ws-a", Kind: "device"}, {ID: "worker-1", WorkspaceID: "ws-a", Kind: "worker"},
			{ID: "laptop", WorkspaceID: "ws-b", Kind: "device"}},
		Turns: []store.LigusTurn{
			turn("1", "alice", "ws-a", "laptop", at(0)),             // history
			turn("2", "alice", "ws-a", "laptop", at(9*d)),           // familiar: fine
			turn("3", "alice", "ws-b", "laptop", at(9*d+time.Hour)), // new workspace for alice
			turn("4", "alice", "ws-b", "laptop", at(9*d+2*time.Hour)),
			turn("5", "bob", "ws-b", "laptop", at(9*d)), // bob is new altogether: not drift
			turn("6", "carol", "ws-a", "worker-1", at(0)),
			turn("7", "carol", "ws-b", "worker-1", at(9*d+3*time.Hour)), // worker-1 is not registered in ws-b; carol new there too
		},
	}); err != nil {
		t.Fatal(err)
	}
	now := at(10 * d)
	svc := newService(t, st, now)
	rep, err := svc.Drift(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	type k struct{ kind, who, ws string }
	got := map[k]int{}
	for _, it := range rep.Items {
		got[k{it.Kind, it.Agent + it.Host, it.Workspace}] = it.Count
	}
	want := map[k]int{
		{colony.DriftNewWorkspace, "alice", "ws-b"}:        2,
		{colony.DriftNewWorkspace, "carol", "ws-b"}:        1,
		{colony.DriftUnboundHost, "carolworker-1", "ws-b"}: 1,
	}
	if len(got) != len(want) {
		t.Fatalf("items %+v", rep.Items)
	}
	for kk, n := range want {
		if got[kk] != n {
			t.Errorf("%+v = %d, want %d (all %+v)", kk, got[kk], n, rep.Items)
		}
	}
	r := alert.Rule{Name: "h", Kind: alert.KindDrift, Window: alert.Duration{Duration: d}, ColonyParams: alert.ColonyParams{Check: "unbound_host"}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	obs, _ := svc.Observe(ctx, r, now)
	if len(obs) != 1 || obs[0].Labels["host"] != "worker-1" || !obs[0].Active {
		t.Errorf("unbound host alert %+v", obs)
	}
	r.Check = "new_territory"
	if obs, _ := svc.Observe(ctx, r, now); len(obs) != 2 {
		t.Errorf("new territory alerts %+v", obs)
	}
}

func TestDetectDriftRepo(t *testing.T) {
	ps := []colony.Presence{
		{Agent: "alice", Kind: "repo", Territory: "h:repo1", Time: at(0)},
		{Agent: "alice", Kind: "repo", Territory: "h:repo2", Time: at(48 * time.Hour)},
		{Agent: "alice", Kind: "repo", Territory: "h:repo1", Time: at(49 * time.Hour)},
	}
	items := colony.DetectDrift(ps, nil, at(24*time.Hour), at(72*time.Hour))
	if len(items) != 1 || items[0].Kind != colony.DriftNewRepo || items[0].Repo != "h:repo2" || items[0].Count != 1 {
		t.Fatalf("items %+v", items)
	}
}
