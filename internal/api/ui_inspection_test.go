package api_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

var t0 = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func i64(v int64) *int64 { return &v }

func turn(agent string, o model.Outcome, ago time.Duration) model.Turn {
	start := t0.Add(-ago)
	return model.Turn{ID: fmt.Sprintf("%s-%d", agent, ago), RunID: "run-" + agent, Runtime: "claude-code", AgentName: agent,
		Outcome: o, Start: start, End: start.Add(time.Minute), DurationMS: i64(60000)}
}

func tile(t *testing.T, in api.Inspection, key string) api.Tile {
	t.Helper()
	for _, x := range in.Tiles {
		if x.Key == key {
			return x
		}
	}
	t.Fatalf("no tile %q", key)
	return api.Tile{}
}

func TestInspectOrderAndEmpty(t *testing.T) {
	got := api.Inspect(api.InspectionInput{Now: t0, Window: 24 * time.Hour})
	want := []string{"queenright", "brood", "stores", "space", "swarm", "pests", "temperament", "entrance"}
	if len(got.Tiles) != len(want) {
		t.Fatalf("tiles: %d", len(got.Tiles))
	}
	for i, k := range want {
		x := got.Tiles[i]
		if x.Key != k {
			t.Errorf("tile %d = %s, want %s", i, x.Key, k)
		}
		if x.Status != api.TileUnknown {
			t.Errorf("%s on an empty store: %s (%s), want unknown", k, x.Status, x.Reason)
		}
		if x.Reason == "" || !strings.HasPrefix(x.Link, "#/") || x.Question == "" || x.Check == "" {
			t.Errorf("%s incomplete: %+v", k, x)
		}
	}
	if got.Status != api.TileUnknown {
		t.Errorf("overall: %s", got.Status)
	}
}

func TestInspectQueenright(t *testing.T) {
	in := api.InspectionInput{Now: t0, Window: 24 * time.Hour, LastDone: t0.Add(-5 * time.Minute)}
	if x := tile(t, api.Inspect(in), "queenright"); x.Status != api.TileOK {
		t.Errorf("recent completion: %+v", x)
	}
	in.LastDone = t0.Add(-3 * time.Hour)
	in.OpenTurns = []model.Turn{{ID: "o", Open: true}}
	if x := tile(t, api.Inspect(in), "queenright"); x.Status != api.TileBad || !strings.Contains(x.Reason, "1 turn open") {
		t.Errorf("open work, nothing completing: %+v", x)
	}
	in.OpenTurns = nil
	if x := tile(t, api.Inspect(in), "queenright"); x.Status != api.TileUnknown || !strings.HasPrefix(x.Reason, "Idle") {
		t.Errorf("idle: %+v", x)
	}
}

func TestInspectBroodAgentVsPlatform(t *testing.T) {
	var turns []model.Turn
	// A solid column: "coder" fails 4 of 5; others succeed.
	for i := range 5 {
		o := model.OutcomeError
		if i == 0 {
			o = model.OutcomeSuccess
		}
		turns = append(turns, turn("coder", o, time.Duration(i+1)*time.Hour))
	}
	for i := range 10 {
		turns = append(turns, turn("reviewer", model.OutcomeSuccess, time.Duration(i+1)*time.Minute))
		turns = append(turns, turn("planner", model.OutcomeSuccess, time.Duration(i+1)*time.Minute+time.Second))
	}
	x := tile(t, api.Inspect(api.InspectionInput{Now: t0, Window: 24 * time.Hour, Turns: turns}), "brood")
	if x.Status != api.TileBad || !strings.Contains(x.Reason, "Agent problem: coder (claude-code) (4/5)") {
		t.Errorf("solid column: %s %q", x.Status, x.Reason)
	}
	if x.Grid[0].Agent != "coder (claude-code)" || len(x.Grid[0].Cells) != 5 || x.Grid[0].Cells[4] != "success" {
		t.Errorf("grid: %+v", x.Grid)
	}
	// Spotty: one failure each across three agents out of 25 → 12%, warn.
	turns = nil
	for i := range 25 {
		a := []string{"a", "b", "c", "d", "e"}[i%5]
		o := model.OutcomeSuccess
		if i < 3 {
			o = model.OutcomeEmpty
		}
		turns = append(turns, turn(a, o, time.Duration(i+1)*time.Minute))
	}
	x = tile(t, api.Inspect(api.InspectionInput{Now: t0, Window: 24 * time.Hour, Turns: turns}), "brood")
	if x.Status != api.TileWarn || !strings.Contains(x.Reason, "across 3 agents") {
		t.Errorf("spotty: %s %q", x.Status, x.Reason)
	}
}

func TestInspectStores(t *testing.T) {
	in := api.InspectionInput{Now: t0, Window: 24 * time.Hour, HaveCost: true, SpendToday: 3.5, Plans: []ledger.WindowStatus{
		{Plan: "claude-max", Window: "five_hour", UsedRatio: 0.64, ResetsAt: t0.Add(2 * time.Hour)},
		{Plan: "claude-max", Window: "seven_day", UsedRatio: 0.83},
	}}
	x := tile(t, api.Inspect(in), "stores")
	if x.Status != api.TileWarn || !strings.Contains(x.Reason, "seven_day at 83%") {
		t.Errorf("80%%: %s %q", x.Status, x.Reason)
	}
	in.Plans[0].Forecast = cost.Forecast{ExhaustsBeforeReset: true, ExhaustAt: t0.Add(time.Hour)}
	x = tile(t, api.Inspect(in), "stores")
	if x.Status != api.TileBad || !strings.Contains(x.Reason, "run out before it resets") {
		t.Errorf("forecast: %s %q", x.Status, x.Reason)
	}
	if x := tile(t, api.Inspect(api.InspectionInput{Now: t0, Window: time.Hour}), "stores"); x.Status != api.TileUnknown {
		t.Errorf("no cost engine: %+v", x)
	}
}

func TestInspectCongestionNamesBottleneck(t *testing.T) {
	in := api.InspectionInput{Now: t0, Window: 24 * time.Hour,
		Turns:  []model.Turn{turn("a", model.OutcomeSuccess, time.Minute)},
		Stalls: []model.Stall{{SubjectKind: "run", SubjectID: "r1", RootID: "root1", Reason: model.StallAwaitingGate, Since: t0.Add(-2 * time.Hour)}},
		Endpoints: []api.EndpointView{{Endpoint: "gpu-a", Profile: "llamacpp",
			Latest: api.EndpointSample{At: t0, SlotsBusy: 4, SlotsTotal: 4, Waiting: 3, Running: 4, Pressure: 0.5}}},
	}
	x := tile(t, api.Inspect(in), "space")
	if x.Status != api.TileBad || !strings.Contains(x.Reason, "1 gate awaiting review") || x.Link != "#/runs/root1" {
		t.Errorf("gate: %s %q %s", x.Status, x.Reason, x.Link)
	}
	in.Stalls = nil
	x = tile(t, api.Inspect(in), "space")
	if x.Status != api.TileWarn || !strings.Contains(x.Reason, "gpu-a: 4/4 slots busy, 3 waiting") {
		t.Errorf("endpoint: %s %q", x.Status, x.Reason)
	}
	// Hand-off wait: slow pickup by "reviewer".
	in.Endpoints = nil
	in.Runs = []model.Run{{ID: "r2", AgentName: "reviewer"}}
	in.Edges = []model.Edge{{From: "r1", To: "r2", Kind: model.EdgeHandoff, ReadyAt: t0.Add(-time.Hour), ClaimedAt: t0, WaitMS: 3_600_000}}
	x = tile(t, api.Inspect(in), "space")
	if x.Status != api.TileWarn || !strings.Contains(x.Reason, "Hand-offs to reviewer wait p95 1h") {
		t.Errorf("handoff: %s %q", x.Status, x.Reason)
	}
}

func TestInspectSwarmPestsTemperamentEntrance(t *testing.T) {
	var runs []model.Run
	runs = append(runs, model.Run{ID: "root", RootID: "root", End: t0})
	for i := range 12 {
		runs = append(runs, model.Run{ID: fmt.Sprint("c", i), RootID: "root", ParentID: "root", AgentName: "w", End: t0})
	}
	in := api.InspectionInput{Now: t0, Window: 24 * time.Hour, Runs: runs,
		HaveAlerts: true, Alerts: []store.Alert{{Rule: "daily-spend", Severity: "warning", State: store.AlertFiring, Summary: "spend today $30"}},
		HaveLigus: true, Proposals: []store.LigusProposal{
			{ID: "p1", Status: "approved", CreatedAt: t0.Add(-time.Hour), DecidedAt: t0},
			{ID: "p2", Status: "rejected", CreatedAt: t0.Add(-time.Hour), DecidedAt: t0},
			{ID: "p3", Status: "rejected", CreatedAt: t0.Add(-time.Hour), DecidedAt: t0},
		},
		Hosts:   []model.HostLiveness{{HostID: "server", LastSeen: t0.Add(-time.Hour)}, {HostID: "desk", LastSeen: t0}},
		Traffic: []model.Turn{turn("a", model.OutcomeSuccess, 30*time.Minute), turn("a", model.OutcomeSuccess, 90*time.Minute)},
	}
	got := api.Inspect(in)
	if x := tile(t, got, "swarm"); x.Status != api.TileWarn || !strings.Contains(x.Reason, "fan-out 12") || x.Link != "#/runs/root" {
		t.Errorf("swarm: %s %q %s", x.Status, x.Reason, x.Link)
	}
	if x := tile(t, got, "pests"); x.Status != api.TileWarn || x.Reason != "spend today $30" {
		t.Errorf("pests: %s %q", x.Status, x.Reason)
	}
	if x := tile(t, got, "temperament"); x.Status != api.TileBad || !strings.HasPrefix(x.Reason, "67% rejected") {
		t.Errorf("temperament: %s %q", x.Status, x.Reason)
	}
	x := tile(t, got, "entrance")
	if x.Status != api.TileWarn || x.Reason != "Down: server" || len(x.Series) != 24 || x.Series[23] != 1 || x.Series[22] != 1 {
		t.Errorf("entrance: %s %q %v", x.Status, x.Reason, x.Series)
	}
	if got.Status != api.TileBad {
		t.Errorf("overall: %s", got.Status)
	}
	in.Stalls = []model.Stall{{Reason: model.StallHostOffline, HostID: "server"}}
	if x := tile(t, api.Inspect(in), "entrance"); x.Status != api.TileBad || !strings.Contains(x.Reason, "stranded") {
		t.Errorf("stranded: %s %q", x.Status, x.Reason)
	}
}

// TestInspectionEndpoint runs the handler over a replayed fixture,
// evaluated as of just after its last turn.
func TestInspectionEndpoint(t *testing.T) {
	srv, st, _ := costServer(t)
	turns, err := st.Turns(context.Background(), store.TurnFilter{Limit: 100})
	if err != nil || len(turns) == 0 {
		t.Fatalf("turns: %v %d", err, len(turns))
	}
	at := turns[0].Start.Add(10 * time.Minute).UTC().Format(time.RFC3339)
	var got api.Inspection
	if code := get(t, srv, "/api/v1/inspection?at="+at, &got); code != 200 {
		t.Fatalf("code %d", code)
	}
	if len(got.Tiles) != 8 {
		t.Fatalf("tiles: %+v", got)
	}
	if x := tile(t, got, "queenright"); x.Status != api.TileOK {
		t.Errorf("queenright: %+v", x)
	}
	if x := tile(t, got, "stores"); x.Status != api.TileUnknown || !strings.Contains(x.Reason, "No plan windows") {
		t.Errorf("stores: %+v", x)
	}
	if x := tile(t, got, "entrance"); len(x.Series) != 24 {
		t.Errorf("entrance: %+v", x)
	}
	for _, bad := range []string{"?at=yesterday", "?window=0s", "?window=xd"} {
		if code := get(t, srv, "/api/v1/inspection"+bad, nil); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

// Open turns nothing has touched for a while are most likely abandoned:
// the home page shows them as idle (unknown, grey), never as a failure,
// while recent open work that is not completing still is.
func TestInspectStaleOpenTurnsAreNotFailures(t *testing.T) {
	stale := model.Turn{ID: "s", Open: true, AgentName: "main", Runtime: "claude-code", Start: t0.Add(-8 * 24 * time.Hour),
		LastProgress: t0.Add(-8*24*time.Hour + time.Minute)}
	in := api.InspectionInput{Now: t0, Window: 24 * time.Hour, LastDone: t0.Add(-8 * 24 * time.Hour), OpenTurns: []model.Turn{stale, stale}}
	got := api.Inspect(in)
	q := tile(t, got, "queenright")
	if q.Status != api.TileUnknown || q.Badge != "Idle" || !strings.Contains(q.Reason, "No recent activity") || !strings.Contains(q.Reason, "abandoned?") {
		t.Errorf("stale open turns: %+v", q)
	}
	if got.Status == api.TileBad {
		t.Errorf("overall is %s for stale open turns", got.Status)
	}
	// Recent progress: the same turn is in flight, and nothing completing
	// is a real problem.
	active := stale
	active.LastProgress = t0.Add(-5 * time.Minute)
	in.OpenTurns = []model.Turn{active}
	if q := tile(t, api.Inspect(in), "queenright"); q.Status != api.TileBad || q.Badge != "" {
		t.Errorf("active open turn: %+v", q)
	}
	// In the brood grid a stale open turn is its own grey cell and never
	// counts as a failure.
	in.Turns = []model.Turn{{ID: "g", Open: true, AgentName: "a", Runtime: "x", Start: t0.Add(-3 * time.Hour)}}
	b := tile(t, api.Inspect(in), "brood")
	if len(b.Grid) != 1 || b.Grid[0].Cells[0] != "stale" || b.Grid[0].Failed != 0 {
		t.Errorf("brood grid: %+v", b.Grid)
	}
}

// Tiles without data say how to light them up.
func TestInspectEnableHints(t *testing.T) {
	got := api.Inspect(api.InspectionInput{Now: t0, Window: 24 * time.Hour, GRPC: "127.0.0.1:14317"})
	for _, k := range []string{"queenright", "brood", "stores", "space", "swarm", "temperament", "entrance"} {
		x := tile(t, got, k)
		if x.Enable == nil || x.Enable.Command == "" || x.Enable.Text == "" {
			t.Errorf("%s: no Enable hint: %+v", k, x)
		}
	}
	if c := tile(t, got, "queenright").Enable.Command; c != "swarmwatch wrap -grpc http://127.0.0.1:14317 -- claude" {
		t.Errorf("connect command for a non-default receiver: %q", c)
	}
	in := api.InspectionInput{Now: t0, Window: 24 * time.Hour, HaveCost: true}
	if x := tile(t, api.Inspect(in), "stores"); x.Enable == nil || !strings.Contains(x.Enable.Command, "swarmwatch statusline") {
		t.Errorf("stores without plan windows: %+v", x.Enable)
	}
}

// Tile headings are short plain noun phrases saying what each tile
// measures; the question stays as the subtitle.
func TestTileTitlesAreShortNouns(t *testing.T) {
	ins := api.Inspect(api.InspectionInput{Now: time.Now(), Window: 24 * time.Hour})
	if len(ins.Tiles) != 8 {
		t.Fatalf("tiles: %d", len(ins.Tiles))
	}
	seen := map[string]bool{}
	for _, tl := range ins.Tiles {
		words := strings.Fields(tl.Title)
		if len(words) == 0 || len(words) > 4 || strings.HasSuffix(tl.Title, "?") || seen[tl.Title] {
			t.Errorf("%s: title %q is not a short, unique noun phrase", tl.Key, tl.Title)
		}
		seen[tl.Title] = true
		if !strings.HasSuffix(tl.Question, "?") {
			t.Errorf("%s: question %q", tl.Key, tl.Question)
		}
		for _, bee := range []string{"queen", "brood", "swarm", "pest", "stores", "entrance", "temperament"} {
			if strings.Contains(strings.ToLower(tl.Title), bee) {
				t.Errorf("%s: title %q uses a bee word", tl.Key, tl.Title)
			}
		}
	}
}
