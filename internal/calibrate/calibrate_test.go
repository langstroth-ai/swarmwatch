package calibrate_test

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func offline(t *testing.T) []calibrate.Prediction {
	t.Helper()
	f, err := os.Open(testfixtures.Path("calibration", "offline-known-calibration.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reps, outs, err := calibrate.ReadOffline(f)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string][]store.Outcome{}
	for _, o := range outs {
		byID[o.SubjectID] = append(byID[o.SubjectID], o)
	}
	var rows []store.CalibrationRow
	for _, r := range reps {
		rows = append(rows, store.CalibrationRow{Report: r, Outcomes: byID[r.SubjectID]})
	}
	return calibrate.Predictions(rows)
}

// C2: synthetic outcomes with known calibration give hand-computed Brier
// score and reliability bins; a cell below the minimum reports insufficient
// data and falls back.
func TestAcceptanceC2_KnownCalibration(t *testing.T) {
	ps := offline(t)
	if len(ps) != 55 {
		t.Fatalf("predictions: %d", len(ps))
	}
	cells := calibrate.Cells(ps, calibrate.DefaultMinN, calibrate.Options{Seed: 1})
	byKey := map[string]calibrate.Cell{}
	for _, c := range cells {
		byKey[c.Agent+"/"+c.Model+"/"+c.TaskType] = c
	}
	// alpha/m1/refactor: 20 at 0.9 with 18 successes, 20 at 0.3 with 6.
	// Brier = (18·0.01 + 2·0.81 + 6·0.49 + 14·0.09) / 40 = 6.0 / 40 = 0.15;
	// both bins are perfectly calibrated (reliability 0); base rate 0.6,
	// resolution 0.5·0.09 + 0.5·0.09 = 0.09, uncertainty 0.24;
	// 0 − 0.09 + 0.24 = 0.15.
	c := byKey["alpha/m1/refactor"]
	if c.Insufficient || c.Score == nil || c.N != 40 {
		t.Fatalf("alpha refactor cell: %+v", c)
	}
	s := *c.Score
	if !near(s.Brier, 0.15) || !near(s.Reliability, 0) || !near(s.Resolution, 0.09) || !near(s.Uncertainty, 0.24) || !near(s.BaseRate, 0.6) {
		t.Fatalf("score: %+v", s)
	}
	if !near(s.Reliability-s.Resolution+s.Uncertainty, s.Brier) {
		t.Error("decomposition does not add up")
	}
	if len(s.Curve) != 2 || s.Curve[0].Lo != 0.3 || s.Curve[0].N != 20 || !near(s.Curve[0].Observed, 0.3) ||
		s.Curve[1].Lo != 0.9 || !near(s.Curve[1].Observed, 0.9) || !near(s.Curve[1].MeanConf, 0.9) {
		t.Fatalf("curve: %+v", s.Curve)
	}
	// Wilson 95% for 18/20 (hand-computed: 0.6990 .. 0.9721).
	if math.Abs(s.Curve[1].CILo-0.6990) > 5e-4 || math.Abs(s.Curve[1].CIHi-0.9721) > 5e-4 {
		t.Errorf("Wilson interval %v..%v", s.Curve[1].CILo, s.Curve[1].CIHi)
	}
	if !(s.BrierCILo < s.Brier && s.Brier < s.BrierCIHi) {
		t.Errorf("bootstrap interval %v..%v around %v", s.BrierCILo, s.BrierCIHi, s.Brier)
	}
	again := calibrate.Score(ps[:40], calibrate.Options{Seed: 1})
	if again.BrierCILo != s.BrierCILo {
		t.Error("bootstrap must be deterministic for a seed")
	}

	docs := byKey["alpha/m1/docs"]
	if !docs.Insufficient || docs.Score != nil || docs.Fallback == nil || docs.Fallback.Level != calibrate.LevelAgentModel || docs.Fallback.N != 45 {
		t.Fatalf("alpha docs: %+v", docs)
	}
	beta := byKey["beta/m2/docs"]
	if !beta.Insufficient || beta.Fallback != nil || beta.N != 10 {
		t.Fatalf("beta docs: %+v", beta)
	}
	// With a lower minimum the beta cell scores: all failures at 0.8 → 0.64.
	for _, c := range calibrate.Cells(ps, 10, calibrate.Options{Bootstrap: -1}) {
		if c.Agent == "beta" && (c.Score == nil || !near(c.Score.Brier, 0.64) || !near(c.Score.Reliability, 0.64)) {
			t.Errorf("beta at min 10: %+v", c)
		}
	}
}

func TestFallbackToAgent(t *testing.T) {
	var ps []calibrate.Prediction
	for i := range 30 {
		model := "m1"
		if i%2 == 0 {
			model = "m2"
		}
		ps = append(ps, calibrate.Prediction{Agent: "a", Model: model, TaskType: "t", Confidence: 0.5, Success: i%2 == 0})
	}
	for _, c := range calibrate.Cells(ps, 30, calibrate.Options{Bootstrap: -1}) {
		if !c.Insufficient || c.Fallback == nil || c.Fallback.Level != calibrate.LevelAgent || c.Fallback.N != 30 {
			t.Errorf("%+v", c)
		}
	}
	// No task type: the agent name stands in.
	if got := calibrate.Cells([]calibrate.Prediction{{Agent: "coder", Confidence: 1, Success: true}}, 1, calibrate.Options{}); got[0].TaskType != "coder" {
		t.Errorf("task type fallback: %+v", got)
	}
}

// C4: an approved proposal that is reverted inside the window counts as a
// failure in the rolling window; a follow-up fix turn is linked.
func TestAcceptanceC4_RevertAndFollowUp(t *testing.T) {
	t0 := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	week := 7 * 24 * time.Hour
	turns := []calibrate.TurnRef{
		{TurnID: "fix-1", Time: t0.Add(2 * time.Hour), Branch: "hive/chat/c1"},
		{TurnID: "fix-2", Time: t0.Add(3 * time.Hour), ProposalID: "p1"},
		{TurnID: "late", Time: t0.Add(8 * 24 * time.Hour), ProposalID: "p1"}, // outside the window
		{TurnID: "before", Time: t0.Add(-time.Hour), ProposalID: "p1"},       // before the decision
		{TurnID: "other", Time: t0.Add(time.Hour), ProposalID: "p2"},
	}
	v := calibrate.JudgeProposal(calibrate.ProposalHistory{ProposalID: "p1", Status: "applied", DecidedAt: t0,
		RevertedAt: t0.Add(26 * time.Hour), Branch: "hive/chat/c1"}, turns, week)
	if v.Success || v.Kind != calibrate.SignalRevert {
		t.Fatalf("reverted proposal: %+v", v)
	}
	if len(v.FollowUps) != 2 || v.FollowUps[0] != "fix-1" || v.FollowUps[1] != "fix-2" {
		t.Fatalf("follow-ups: %v", v.FollowUps)
	}
	// Reverted after the window: the decision stands.
	late := calibrate.JudgeProposal(calibrate.ProposalHistory{ProposalID: "p3", Status: "approved", DecidedAt: t0,
		RevertedAt: t0.Add(9 * 24 * time.Hour)}, nil, week)
	if !late.Success || late.Kind != calibrate.SignalDecision {
		t.Fatalf("late revert: %+v", late)
	}
	// In the 7-day rolling window the reverted proposal is a failure: the
	// agent said 0.9 and it failed.
	now := t0.Add(48 * time.Hour)
	ps := []calibrate.Prediction{
		{Agent: "coder", Confidence: 0.9, Success: v.Success, Time: t0},
		{Agent: "coder", Confidence: 0.9, Success: true, Time: t0.Add(-20 * 24 * time.Hour)}, // only in 30d/all
	}
	w7 := calibrate.Window(ps, now, calibrate.Windows["7d"])
	if len(w7) != 1 || w7[0].Success {
		t.Fatalf("7d window: %+v", w7)
	}
	if s := calibrate.Score(w7, calibrate.Options{Bootstrap: -1}); !near(s.Brier, 0.81) {
		t.Errorf("7d Brier %v", s.Brier)
	}
	if len(calibrate.Window(ps, now, calibrate.Windows["30d"])) != 2 || len(calibrate.Window(ps, now, 0)) != 2 {
		t.Error("30d/all windows")
	}
}

func TestResolveHardSignalsFirst(t *testing.T) {
	ok, kind, has := calibrate.Resolve([]calibrate.Signal{
		{Kind: calibrate.SignalJudge, Success: false},
		{Kind: calibrate.SignalDecision, Success: true},
		calibrate.EditSignal(100, 50, 0.2, time.Time{}), // heavy human edits: soft failure
	})
	if !has || !ok || kind != calibrate.SignalDecision {
		t.Errorf("decision beats edits and judge: %v %s", ok, kind)
	}
	ok, kind, _ = calibrate.Resolve([]calibrate.Signal{{Kind: calibrate.SignalCI, Success: true}, {Kind: calibrate.SignalRevert, Success: false},
		{Kind: calibrate.SignalDecision, Success: true}})
	if ok || kind != calibrate.SignalRevert {
		t.Errorf("revert in the hardest tier wins: %v %s", ok, kind)
	}
	if ok, kind, _ := calibrate.Resolve([]calibrate.Signal{{Kind: calibrate.SignalJudge, Success: true}}); !ok || kind != calibrate.SignalJudge {
		t.Error("judge only when nothing harder exists")
	}
	if _, _, has := calibrate.Resolve(nil); has {
		t.Error("no signals")
	}
	if !calibrate.EditSignal(100, 10, 0.2, time.Time{}).Success {
		t.Error("light edits succeed")
	}
}

func TestEffortAndJudge(t *testing.T) {
	e := calibrate.ScoreEffort([]calibrate.Estimate{
		{EstimatedSeconds: 3600, ActualSeconds: 1800}, // ln 2
		{EstimatedSeconds: 900, ActualSeconds: 1800},  // -ln 2
		{EstimatedSeconds: 0, ActualSeconds: 10},      // skipped
	})
	if e.N != 2 || !near(e.Bias, 0) || !near(e.MeanAbs, math.Ln2) || !near(e.Factor, 2) {
		t.Errorf("effort: %+v", e)
	}
	a := calibrate.JudgeAgreement([]calibrate.JudgedPair{{true, true}, {true, true}, {false, false}, {true, false}})
	// po = 0.75; judge yes 0.75, human yes 0.5 → pe = 0.375 + 0.125 = 0.5; κ = 0.5.
	if a.N != 4 || !near(a.Agreement, 0.75) || !near(a.Kappa, 0.5) {
		t.Errorf("agreement: %+v", a)
	}
	n := 0
	for i := range 10000 {
		if calibrate.Sample("turn-"+string(rune('a'+i%26))+time.Duration(i).String(), 0.1) {
			n++
		}
	}
	if n < 800 || n > 1200 {
		t.Errorf("10%% sample took %d of 10000", n)
	}
	first := calibrate.Sample("x", 0.5)
	if calibrate.Sample("x", 0.5) != first {
		t.Error("sampling must be deterministic")
	}
}

func TestWilsonEdges(t *testing.T) {
	if lo, hi := calibrate.Wilson(0, 0, 1.96); lo != 0 || hi != 1 {
		t.Error("n=0")
	}
	if lo, _ := calibrate.Wilson(10, 10, 1.96); lo <= 0.6 || lo >= 1 {
		t.Errorf("10/10 lower bound %v", lo)
	}
	if calibrate.BinIndex(1, 10) != 9 || calibrate.BinIndex(0, 10) != 0 || calibrate.BinIndex(0.35, 10) != 3 {
		t.Error("bins")
	}
}

func TestReadOfflineRejectsBadLines(t *testing.T) {
	for _, bad := range []string{`{"agent":"a"}`, `{"item_id":"x","agent":"a","confidence":1.5}`, `{"item_id":"x","agent":"a","extra":1}`} {
		if _, _, err := calibrate.ReadOffline(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
