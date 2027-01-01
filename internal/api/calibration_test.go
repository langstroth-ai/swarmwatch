package api_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

type calResp struct {
	Window string
	MinN   int `json:"min_n"`
	Series map[string]api.CalibrationSeries
}

// C5: offline (source=offline) and live series stay separate in the API.
func TestAcceptanceC5_LiveAndOfflineSeparate(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Offline: the known-calibration benchmark (alpha/m1 is in it), dated
	// now so the 30d window holds it.
	f, err := os.Open(testfixtures.Path("calibration", "offline-known-calibration.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	reps, outs, err := calibrate.ReadOffline(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range reps {
		reps[i].Time, outs[i].Time = now.Add(-time.Hour), now.Add(-time.Hour)
	}
	if err := st.AppendSelfReports(ctx, reps); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendOutcomes(ctx, outs); err != nil {
		t.Fatal(err)
	}
	// Live: 30 turns of the same agent and model, always 0.5 confident, all
	// approved proposals; plus an estimate.
	var live []store.SelfReport
	var lo []store.Outcome
	half := 0.5
	for i := range 30 {
		id := fmt.Sprintf("turn-%d", i)
		live = append(live, store.SelfReport{ID: "sr-" + id, SubjectKind: "turn", SubjectID: id, Agent: "alpha", Model: "m1",
			TaskType: "refactor", Confidence: &half, EstimateS: 600, Source: store.CalibrationLive, Origin: "attributes", Time: now.Add(-time.Minute)})
		lo = append(lo, store.Outcome{ID: "o-" + id, SubjectKind: "turn", SubjectID: id, Kind: calibrate.SignalDecision, Success: true,
			ActualS: 1200, Source: store.CalibrationLive, Time: now})
	}
	if err := st.AppendSelfReports(ctx, live); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendOutcomes(ctx, lo); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&api.Server{Store: st}).Handler())
	defer srv.Close()

	var both calResp
	if code := get(t, srv, "/api/v1/calibration?agent=alpha&model=m1&task_type=refactor", &both); code != 200 {
		t.Fatalf("status %d", code)
	}
	lv, off := both.Series["live"], both.Series["offline"]
	if len(lv.Cells) != 1 || lv.Cells[0].N != 30 || lv.Cells[0].Score == nil || lv.Cells[0].Score.Brier != 0.25 {
		t.Fatalf("live: %+v", lv.Cells)
	}
	if len(off.Cells) != 1 || off.Cells[0].N != 40 || off.Cells[0].Score == nil || off.Cells[0].Score.Brier < 0.1499 || off.Cells[0].Score.Brier > 0.1501 {
		t.Fatalf("offline: %+v", off.Cells)
	}
	if lv.Effort.N != 30 || lv.Effort.Factor < 1.99 || off.Effort.N != 0 {
		t.Errorf("effort: live %+v offline %+v", lv.Effort, off.Effort)
	}
	var only calResp
	get(t, srv, "/api/v1/calibration?source=offline&window=all", &only)
	if _, ok := only.Series["live"]; ok || only.Series["offline"].Reports != 55 || only.Window != "all" || only.MinN != 30 {
		t.Fatalf("offline only: %+v", only)
	}
	var small calResp
	get(t, srv, "/api/v1/calibration?source=live&min_n=40", &small)
	if c := small.Series["live"].Cells[0]; !c.Insufficient || c.Fallback != nil {
		t.Errorf("min_n=40: %+v", c)
	}
	for _, bad := range []string{"?window=1y", "?source=mixed", "?min_n=0"} {
		if code := get(t, srv, "/api/v1/calibration"+bad, nil); code != 400 {
			t.Errorf("%s: status %d", bad, code)
		}
	}

	// Claims and accuracy.
	c := store.Claim{ID: "c1", SubjectKind: "turn", SubjectID: "turn-1", Agent: "alpha", Kind: claims.KindClosedProposals,
		Targets: []string{"A"}, Origin: "attributes", Time: now, State: store.ClaimUnverifiable}
	if err := st.AppendClaims(ctx, []store.Claim{c}); err != nil {
		t.Fatal(err)
	}
	c.State, c.Results = store.ClaimVerified, []store.TargetResult{{Target: "A", State: store.ClaimVerified}}
	if err := st.SetClaimVerdicts(ctx, []store.Claim{c}); err != nil {
		t.Fatal(err)
	}
	var cl struct {
		Claims   []store.Claim
		Accuracy []claims.Accuracy
	}
	get(t, srv, "/api/v1/claims?agent=alpha", &cl)
	if len(cl.Claims) != 1 || cl.Claims[0].State != store.ClaimVerified || len(cl.Accuracy) != 1 || cl.Accuracy[0].Rate != 1 {
		t.Fatalf("claims: %+v", cl)
	}
}
