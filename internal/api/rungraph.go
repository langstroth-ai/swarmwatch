package api

// Run-graph endpoints (PLAN.md WS2), all GET, JSON:
//
//	/api/v1/turns?run=&root=&agent=&runtime=&outcome=&open=&endpoint=&host=&since=&until=&limit=
//	                                 turns, newest first (oldest first when run or root is set);
//	                                 since/until are RFC 3339 or unix seconds
//	/api/v1/runs/{id}/turns          turns of run {id}
//	/api/v1/runs/{id}/graph          the tree containing {id} with turns, current stalls and
//	                                 derived metrics (depth, fan-out, critical path, self vs total usage)
//	/api/v1/stalls?kind=&root=&reason=   current stall verdicts

import (
	"net/http"
	"strconv"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// RunGraph is the /runs/{id}/graph response.
type RunGraph struct {
	store.Tree
	Turns   []model.Turn         `json:"turns"`
	Stalls  []model.Stall        `json:"stalls"`
	Metrics rungraph.TreeMetrics `json:"metrics"`
}

func (s *Server) registerRunGraph(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/turns", s.listTurns)
	mux.HandleFunc("GET /api/v1/runs/{id}/turns", s.runTurns)
	mux.HandleFunc("GET /api/v1/runs/{id}/graph", s.runGraph)
	mux.HandleFunc("GET /api/v1/runs/{id}/inference", s.runInference) // ui_calls.go
	mux.HandleFunc("GET /api/v1/stalls", s.listStalls)
}

func (s *Server) listTurns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.TurnFilter{RunID: q.Get("run"), RootID: q.Get("root"), AgentName: q.Get("agent"), Runtime: q.Get("runtime"),
		Outcome: model.Outcome(q.Get("outcome")), Endpoint: q.Get("endpoint"), Host: q.Get("host"),
		HostNames: s.hostNames(q.Get("host"))}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	switch q.Get("open") {
	case "1", "true":
		v := true
		f.Open = &v
	case "0", "false":
		v := false
		f.Open = &v
	}
	var err1, err2 error
	f.Since, err1 = parseTime(q.Get("since"))
	f.Until, err2 = parseTime(q.Get("until"))
	if err1 != nil || err2 != nil {
		writeErr(w, http.StatusBadRequest, "since/until: want RFC 3339 or unix seconds")
		return
	}
	turns, err := s.Store.Turns(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"turns": turns})
}

func (s *Server) runTurns(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.Store.GetRun(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	turns, err := s.Store.Turns(r.Context(), store.TurnFilter{RunID: id, Limit: 10000})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"turns": turns})
}

func (s *Server) runGraph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, err := s.Store.Tree(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	g := RunGraph{Tree: t, Metrics: rungraph.Analyze(t.Runs)}
	if g.Turns, err = s.Store.Turns(ctx, store.TurnFilter{RootID: t.RootID, Limit: 10000}); err != nil {
		s.fail(w, err)
		return
	}
	if g.Stalls, err = s.Store.Stalls(ctx, store.StallFilter{RootID: t.RootID}); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, g)
}

func (s *Server) listStalls(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	stalls, err := s.Store.Stalls(r.Context(), store.StallFilter{SubjectKind: q.Get("kind"), RootID: q.Get("root"),
		Reason: model.StallReason(q.Get("reason"))})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"stalls": stalls})
}
