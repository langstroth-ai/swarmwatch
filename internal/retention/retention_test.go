package retention_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/retention"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func open(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

var t0 = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func gauge(name string, at time.Time, v float64, ep string) model.MetricPoint {
	return model.MetricPoint{Name: name, Runtime: "llamacpp", Time: at, Value: v, Labels: map[string]string{"endpoint": ep}}
}

func TestRollupsAggregateAndResume(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	var pts []model.MetricPoint
	// Two series, 15 s scrapes over 3 minutes; values rise 1, 2, 3, ...
	for i := 0; i < 12; i++ {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		pts = append(pts, gauge("llamacpp:requests_deferred", at, float64(i+1), "a"), gauge("llamacpp:requests_deferred", at, 10, "b"))
	}
	if _, err := st.WriteBatch(ctx, model.Batch{Metrics: pts}); err != nil {
		t.Fatal(err)
	}
	// Roll up only the first two minutes, then resume.
	if _, err := st.RollupMetrics(ctx, store.RollupMinute, t0.Add(2*time.Minute+30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RollupMetrics(ctx, store.RollupMinute, t0.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Re-running over the same span must not double count.
	if n, err := st.RollupMetrics(ctx, store.RollupMinute, t0.Add(10*time.Minute)); err != nil || n != 0 {
		t.Fatalf("rerun wrote %d, %v", n, err)
	}
	rs, err := st.MetricRollups(ctx, store.RollupQuery{Name: "llamacpp:requests_deferred", Resolution: store.RollupMinute,
		Labels: map[string]string{"endpoint": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 3 {
		t.Fatalf("1m buckets = %d, want 3: %+v", len(rs), rs)
	}
	b := rs[1] // samples 5..8
	if b.Count != 4 || b.Min != 5 || b.Max != 8 || b.Last != 8 || b.Avg() != 6.5 || !b.Bucket.Equal(t0.Add(time.Minute)) {
		t.Errorf("bucket = %+v", b)
	}
	if _, err := st.RollupMetrics(ctx, store.RollupHour, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	hs, err := st.MetricRollups(ctx, store.RollupQuery{Name: "llamacpp:requests_deferred", Resolution: store.RollupHour})
	if err != nil || len(hs) != 2 {
		t.Fatalf("1h buckets = %+v, %v", hs, err)
	}
	for _, h := range hs {
		if h.Count != 12 {
			t.Errorf("hour bucket count %d", h.Count)
		}
	}
}

func TestPruneKeepsUnrolledPoints(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	now := t0.Add(40 * 24 * time.Hour)
	old, recent := t0, now.Add(-time.Hour)
	b := model.Batch{
		Spans: []model.Span{
			{TraceID: "t", SpanID: "old", Name: "x", Kind: model.KindOther, Runtime: "r", SessionID: "s", Start: old, End: old},
			{TraceID: "t", SpanID: "new", Name: "x", Kind: model.KindOther, Runtime: "r", SessionID: "s", Start: recent, End: recent},
		},
		Events:  []model.Event{{Name: "e", Runtime: "r", Time: old}, {Name: "e", Runtime: "r", Time: recent}},
		Metrics: []model.MetricPoint{gauge("g", old, 1, "a"), gauge("g", recent, 2, "a")},
	}
	if _, err := st.WriteBatch(ctx, b); err != nil {
		t.Fatal(err)
	}
	pol := store.RetentionPolicy{Raw: 30 * 24 * time.Hour, MaxBatch: 1}
	// No hourly rollup yet: old metric points must survive.
	res, err := st.Prune(ctx, pol, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Spans != 1 || res.Events != 1 || res.MetricPoints != 0 {
		t.Fatalf("first prune = %+v", res)
	}
	r := &retention.Runner{Store: st, Policy: pol, Now: func() time.Time { return now }}
	res, err = r.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.MetricPoints != 1 {
		t.Errorf("after rollup prune = %+v, want the old point deleted", res)
	}
	hs, _ := st.MetricRollups(ctx, store.RollupQuery{Name: "g", Resolution: store.RollupHour})
	if len(hs) != 1 || !hs[0].Bucket.Equal(old) {
		t.Errorf("hour rollups = %+v, want the old point's complete hour (the recent hour is still open)", hs)
	}
	var n int
	st.DB().QueryRow(`SELECT COUNT(*) FROM spans`).Scan(&n)
	if n != 1 {
		t.Errorf("spans left %d", n)
	}
	// Rollup retention.
	res, err = st.Prune(ctx, store.RetentionPolicy{Hour: 24 * time.Hour}, now)
	if err != nil || res.HourRollups != 1 {
		t.Errorf("rollup prune = %+v, %v", res, err)
	}
}

// Ligus exporter rows follow the raw retention: rows whose last activity
// is older are pruned, newer ones (and a stage of a kept workflow run, and
// agents and hosts still on the roster) are kept.
func TestPruneLigusRows(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	now := time.Now()
	old, recent := now.Add(-40*24*time.Hour), now.Add(-time.Hour)
	u := store.LigusUpdate{
		Turns: []store.LigusTurn{
			{MessageID: "t-old", SpanID: "s1", WorkspaceID: "w", ChatID: "c", Role: "agent", MsgKind: "message", RunID: "r", CreatedAt: old, CompletedAt: old},
			// Created long ago, completed recently: kept.
			{MessageID: "t-long", SpanID: "s2", WorkspaceID: "w", ChatID: "c", Role: "agent", MsgKind: "message", RunID: "r", CreatedAt: old, CompletedAt: recent},
			{MessageID: "t-new", SpanID: "s3", WorkspaceID: "w", ChatID: "c", Role: "agent", MsgKind: "message", RunID: "r", CreatedAt: recent},
		},
		Proposals: []store.LigusProposal{
			{ID: "p-old", WorkspaceID: "w", ChatID: "c", Kind: "k", Status: "applied", Recount: "applied", RunID: "r", CreatedAt: old, DecidedAt: old},
			{ID: "p-new", WorkspaceID: "w", ChatID: "c", Kind: "k", Status: "open", Recount: "open", RunID: "r", CreatedAt: old, DecidedAt: recent},
		},
		WorkflowRuns: []store.LigusWorkflowRun{
			{ID: "wf-old", WorkspaceID: "w", ChatID: "c", DefinitionID: "d", Status: "completed", RunID: "r", StartedAt: old, UpdatedAt: old, EndedAt: old},
			{ID: "wf-new", WorkspaceID: "w", ChatID: "c", DefinitionID: "d", Status: "running", RunID: "r", StartedAt: old, UpdatedAt: recent},
		},
		StageRuns: []store.LigusStageRun{
			{WorkflowRunID: "wf-old", NodeID: "a", ChatID: "c", Kind: "agent", Status: "succeeded", RunID: "r", StartedAt: old, EndedAt: old},
			// Old, but its workflow run is kept: kept.
			{WorkflowRunID: "wf-new", NodeID: "a", ChatID: "c", Kind: "agent", Status: "succeeded", RunID: "r", StartedAt: old, EndedAt: old},
		},
		Agents: []store.LigusAgent{
			{ID: "a-gone", WorkspaceID: "w", Removed: true},
			{ID: "a-gone-recent", WorkspaceID: "w", Removed: true},
			{ID: "a-live", WorkspaceID: "w"},
		},
		Hosts: []store.LigusHost{
			{ID: "h-gone", WorkspaceID: "w", Kind: "device", Removed: true},
			{ID: "h-live", WorkspaceID: "w", Kind: "device"},
		},
		Edges: []store.LigusEdgeHint{
			{Edge: model.Edge{From: "r1", To: "r2", Kind: model.EdgeHandoff, Evidence: model.EvidenceExplicit, Confidence: 1}},
			{Edge: model.Edge{From: "r2", To: "r3", Kind: model.EdgeHandoff, Evidence: model.EvidenceExplicit, Confidence: 1}},
		},
	}
	if err := st.ApplyLigus(ctx, "src", 1, nil, u); err != nil {
		t.Fatal(err)
	}
	// The exporter stamps edge hints, agents and hosts with the write time:
	// age some of them.
	for _, q := range []string{
		`UPDATE ligus_edge_hints SET updated_ns = ? WHERE from_run = 'r1'`,
		`UPDATE ligus_agents SET updated_ns = ? WHERE id IN ('a-gone', 'a-live')`,
		`UPDATE ligus_hosts SET updated_ns = ? WHERE id IN ('h-gone', 'h-live')`,
	} {
		if _, err := st.DB().ExecContext(ctx, q, old.UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	pol := store.RetentionPolicy{Raw: 30 * 24 * time.Hour, MaxBatch: 1}
	res, err := st.Prune(ctx, pol, now)
	if err != nil {
		t.Fatal(err)
	}
	// t-old, p-old, wf-old, its stage, the r1 hint, a-gone, h-gone.
	if res.Ligus != 7 {
		t.Errorf("pruned %d ligus rows, want 7 (%+v)", res.Ligus, res)
	}
	left := func(q string) []string {
		rows, err := st.DB().QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	for q, want := range map[string]string{
		`SELECT message_id FROM ligus_turns ORDER BY 1`:                  "[t-long t-new]",
		`SELECT id FROM ligus_proposals ORDER BY 1`:                      "[p-new]",
		`SELECT id FROM ligus_workflow_runs ORDER BY 1`:                  "[wf-new]",
		`SELECT workflow_run_id || '/' || node_id FROM ligus_stage_runs`: "[wf-new/a]",
		`SELECT from_run FROM ligus_edge_hints`:                          "[r2]",
		`SELECT id FROM ligus_agents ORDER BY 1`:                         "[a-gone-recent a-live]",
		`SELECT id FROM ligus_hosts ORDER BY 1`:                          "[h-live]",
		`SELECT source FROM ligus_checkpoints`:                           "[src]",
	} {
		if got := fmt.Sprint(left(q)); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	// A second pass prunes nothing; retention 0 keeps everything.
	if res, err := st.Prune(ctx, pol, now); err != nil || res.Ligus != 0 {
		t.Errorf("second prune = %+v, %v", res, err)
	}
	if res, err := st.Prune(ctx, store.RetentionPolicy{}, now.Add(1000*24*time.Hour)); err != nil || res.Ligus != 0 {
		t.Errorf("keep-forever prune = %+v, %v", res, err)
	}
}
