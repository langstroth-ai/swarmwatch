package colony_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// slowGate is bee-inspired-design §22 E4's setup: four workflow runs of
// draft → review (gate) → ship with a deliberately slow review gate, plus a
// fast agent-to-agent hand-off. Times are hours after t0; now is 10h.
//
//	run 1: gate opened 0h, approved; ship started 4h       wait 4h
//	run 2: gate opened 8h, still awaiting approval          wait 2h so far
//	run 3: gate opened 9h, awaiting                         wait 1h
//	run 4: gate opened 9h30, awaiting                       wait 30m
//	alice → bob: ready 5h claimed +30s; ready 6h claimed +10m
func slowGate(t *testing.T) (*colony.Service, time.Time) {
	st := newStore(t)
	g := &graph{session: "chat-1"}
	type wf struct {
		id, gateStatus, shipStatus string
		draftEnd, shipStart        time.Duration
	}
	for _, w := range []wf{
		{"w1", "succeeded", "succeeded", 0, 4 * time.Hour},
		{"w2", "awaiting_approval", "pending", 8 * time.Hour, 0},
		{"w3", "awaiting_approval", "pending", 9 * time.Hour, 0},
		{"w4", "awaiting_approval", "pending", 9*time.Hour + 30*time.Minute, 0},
	} {
		draftEnd := at(w.draftEnd)
		g.stage(w.id, w.id, "", "", "", draftEnd.Add(-time.Hour), draftEnd) // the workflow run itself
		g.stage(w.id+"/draft", w.id, "draft", "agent", "succeeded", draftEnd.Add(-time.Hour), draftEnd)
		g.stage(w.id+"/review", w.id, "review", "gate", w.gateStatus, draftEnd, draftEnd)
		claimed := draftEnd // a pending stage's run starts when first seen: not a real claim
		if w.shipStart > 0 {
			claimed = at(w.shipStart)
		}
		g.stage(w.id+"/ship", w.id, "ship", "agent", w.shipStatus, claimed, claimed)
		g.edge(w.id, w.id+"/draft", model.EdgeStage, draftEnd.Add(-time.Hour), draftEnd.Add(-time.Hour)) // structure, skipped
		g.edge(w.id+"/draft", w.id+"/review", model.EdgeStage, draftEnd, draftEnd)                       // the gate's arrival
		g.edge(w.id+"/review", w.id+"/ship", model.EdgeGate, draftEnd, claimed)
	}
	g.run("alice-1", "alice", at(4*time.Hour), at(5*time.Hour)).run("bob-1", "bob", at(5*time.Hour), at(6*time.Hour))
	g.run("alice-2", "alice", at(5*time.Hour), at(6*time.Hour)).run("bob-2", "bob", at(6*time.Hour), at(7*time.Hour))
	g.edge("alice-1", "bob-1", model.EdgeHandoff, at(5*time.Hour), at(5*time.Hour+30*time.Second))
	g.edge("alice-2", "bob-2", model.EdgeHandoff, at(6*time.Hour), at(6*time.Hour+10*time.Minute))
	g.save(t, st)
	// One proposal went stale in the queue and was dismissed undecided.
	if err := st.ApplyLigus(context.Background(), "src", 1, []byte("{}"), store.LigusUpdate{Proposals: []store.LigusProposal{
		{ID: "p-stale", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "open", RunID: "w2/draft", Dismissed: true,
			CreatedAt: at(2 * time.Hour)},
		{ID: "p-ok", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "approved", RunID: "w1/draft",
			CreatedAt: at(time.Hour), DecidedAt: at(4 * time.Hour)},
	}}); err != nil {
		t.Fatal(err)
	}
	now := at(10 * time.Hour)
	return newService(t, st, now), now
}

func TestTrembleStations(t *testing.T) {
	svc, now := slowGate(t)
	rep, err := svc.Tremble(context.Background(), now, 0)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]colony.Station{}
	for _, s := range rep.Stations {
		by[s.Station] = s
	}
	if len(by) != 2 {
		t.Fatalf("stations %+v: want gate:review and agent:bob only (container and gate-arrival edges are not waits)", rep.Stations)
	}
	g := by["gate:review"]
	// Waits [30m, 1h, 2h, 4h]: nearest-rank median = 1h, p90 = 4h; all over 5m.
	if g.Handoffs != 4 || g.Queued != 3 || g.MedianWaitMS != hms(time.Hour) || g.P90WaitMS != hms(4*time.Hour) ||
		g.MaxWaitMS != hms(4*time.Hour) || g.Tremble != 1 || g.PeakQueue != 3 {
		t.Errorf("gate:review %+v", g)
	}
	// Arrivals in the last hour (ready 9h and 9h30) from the draft stage.
	if g.Produced != 2 || len(g.Feeders) != 1 || g.Feeders[0] != (colony.Feeder{Station: "stage:draft", Produced: 2}) {
		t.Errorf("gate:review feeders %+v produced %d", g.Feeders, g.Produced)
	}
	b := by["agent:bob"]
	// Waits [30s, 10m]: median 30s, p90 10m, half over 5m; never two at once.
	if b.Handoffs != 2 || b.Queued != 0 || b.MedianWaitMS != 30_000 || b.P90WaitMS != hms(10*time.Minute) || b.Tremble != 0.5 ||
		b.PeakQueue != 1 || b.Produced != 0 {
		t.Errorf("agent:bob %+v", b)
	}
	if rep.StaleAbandoned != 1 {
		t.Errorf("stale abandoned %d, want 1", rep.StaleAbandoned)
	}
	if len(rep.Handoffs) != 6 {
		t.Errorf("handoffs %d, want 6 (4 gate + 2 hand-offs)", len(rep.Handoffs))
	}
}

// E4's measurement: the two-sided bottleneck alert names the slow gate and
// only the slow gate.
func TestBottleneckAlertNamesTheGate(t *testing.T) {
	svc, now := slowGate(t)
	r := alert.Rule{Name: "handoff-bottleneck", Kind: alert.KindBottleneck, Window: alert.Duration{Duration: 24 * time.Hour},
		Threshold: 0.5, ColonyParams: alert.ColonyParams{MinQueued: 3}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	obs, err := svc.Observe(context.Background(), r, now)
	if err != nil {
		t.Fatal(err)
	}
	var active []alert.Observation
	for _, o := range obs {
		if o.Active {
			active = append(active, o)
		}
	}
	if len(active) != 1 || active[0].Labels["station"] != "gate:review" || active[0].Value != 1 {
		t.Fatalf("active %+v (all %+v)", active, obs)
	}
	for _, want := range []string{"gate review is the bottleneck", "median wait 1h0m0s", "3 queued (peak 3)",
		"stage:draft 2", "slow them down", "add capacity at review"} {
		if !strings.Contains(active[0].Summary, want) {
			t.Errorf("summary %q lacks %q", active[0].Summary, want)
		}
	}
	// A rule-level wait overrides the config threshold: at 3h only the 4h
	// wait trembles, 1 of 4.
	r.Wait = alert.Duration{Duration: 3 * time.Hour}
	obs, _ = svc.Observe(context.Background(), r, now)
	for _, o := range obs {
		if o.Labels["station"] == "gate:review" && (o.Value != 0.25 || o.Active) {
			t.Errorf("with a 3h wait: %+v", o)
		}
	}
}

func TestTrembleSamples(t *testing.T) {
	svc, now := slowGate(t)
	ss, err := svc.Samples(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, s := range ss {
		got[s.Name+"|"+strings.Join(s.Labels, ",")] = s.Value
	}
	for k, v := range map[string]float64{
		"swarmwatch_handoff_wait_p50_seconds|gate:review,gate": 3600,
		"swarmwatch_handoff_queued|gate:review,gate":           3,
		"swarmwatch_tremble_ratio|agent:bob,agent":             0.5,
		"swarmwatch_handoff_produced|gate:review,gate":         2,
	} {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func hms(d time.Duration) int64 { return d.Milliseconds() }
