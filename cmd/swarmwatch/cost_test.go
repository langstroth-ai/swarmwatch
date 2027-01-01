package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// The metrics/alert plan-window source reads the cost engine's windows.
func TestPlanWindowSource(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "sw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng, err := setupCost(ctx, st, "", redact.Policy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if eng.PlanWindows == nil {
		t.Fatal("no plan-window source")
	}
	now := time.Now().UTC()
	reset := now.Add(10 * time.Minute)
	var samples []store.PlanSample
	for i, r := range []float64{0.5, 0.7, 0.9} {
		samples = append(samples, store.PlanSample{Time: now.Add(time.Duration(i-3) * time.Hour), Source: "statusline",
			Runtime: "claude-code", SessionID: "s", Window: "five_hour", UsedRatio: r, ResetsAt: reset})
	}
	if err := st.AppendPlanSamples(ctx, samples); err != nil {
		t.Fatal(err)
	}
	ws, err := eng.PlanWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 1 || ws[0].Window != "five_hour" || ws[0].UsedRatio != 0.9 || ws[0].Plan == "" || ws[0].ResetsAt.IsZero() {
		t.Errorf("windows %+v", ws)
	}
}
