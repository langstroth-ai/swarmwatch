package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Calibration & claims (PLAN.md WS7):
//
//	/api/v1/calibration?agent=&model=&task_type=&window=7d|30d|all&min_n=30&source=live|offline
//	    calibration cells per agent × model × task type; live and offline
//	    series are returned under separate keys and never combined
//	/api/v1/claims?agent=&state=     claims with verdicts, and claim accuracy per agent

// CalibrationSeries is one source's calibration.
type CalibrationSeries struct {
	Cells    []calibrate.Cell      `json:"cells"`
	Effort   calibrate.EffortScore `json:"effort"`
	Judge    calibrate.Agreement   `json:"judge_agreement"`
	Reports  int                   `json:"reports"`
	Resolved int                   `json:"resolved"`
}

func (s *Server) calibrationStore(w http.ResponseWriter) (store.CalibrationStore, bool) {
	cs, ok := s.Store.(store.CalibrationStore)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "this store does not keep calibration data")
	}
	return cs, ok
}

func (s *Server) calibration(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.calibrationStore(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	window := q.Get("window")
	if window == "" {
		window = "30d"
	}
	d, known := calibrate.Windows[window]
	if !known {
		writeErr(w, http.StatusBadRequest, "window must be 7d, 30d or all")
		return
	}
	minN := calibrate.DefaultMinN
	if v := q.Get("min_n"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, http.StatusBadRequest, "min_n must be a positive integer")
			return
		}
		minN = n
	}
	src := q.Get("source")
	if src != "" && src != store.CalibrationLive && src != store.CalibrationOffline {
		writeErr(w, http.StatusBadRequest, "source must be live or offline")
		return
	}
	now := time.Now()
	var since time.Time
	if d > 0 {
		since = now.Add(-d)
	}
	rows, err := cs.Calibration(r.Context(), store.CalibrationFilter{Agent: q.Get("agent"), Model: q.Get("model"),
		TaskType: q.Get("task_type"), Source: src, Since: since})
	if err != nil {
		s.fail(w, err)
		return
	}
	bySrc := map[string][]store.CalibrationRow{}
	for _, row := range rows {
		bySrc[row.Report.Source] = append(bySrc[row.Report.Source], row)
	}
	series := map[string]CalibrationSeries{}
	for _, name := range []string{store.CalibrationLive, store.CalibrationOffline} {
		if src != "" && src != name {
			continue
		}
		rs := bySrc[name]
		ps := calibrate.Predictions(rs)
		series[name] = CalibrationSeries{
			Cells: nonNil(calibrate.Cells(ps, minN, calibrate.Options{})), Effort: calibrate.ScoreEffort(calibrate.Estimates(rs)),
			Judge: calibrate.JudgeAgreement(calibrate.JudgePairs(rs)), Reports: len(rs), Resolved: len(ps),
		}
	}
	writeJSON(w, map[string]any{"window": window, "min_n": minN, "series": series})
}

func nonNil(cs []calibrate.Cell) []calibrate.Cell {
	if cs == nil {
		return []calibrate.Cell{}
	}
	return cs
}

func (s *Server) claimsList(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.calibrationStore(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	list, err := cs.Claims(r.Context(), store.ClaimFilter{Agent: q.Get("agent"), State: q.Get("state")})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"claims": list, "accuracy": claims.AccuracyByAgent(list)})
}
