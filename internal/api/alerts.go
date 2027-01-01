package api

import (
	"net/http"
	"strconv"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Alerts (PLAN.md WS6):
//
//	/api/v1/alerts?resolved=1     active alerts (firing, then pending); resolved too with resolved=1
//	/api/v1/alerts/history?limit= state transitions, newest first
func (s *Server) alertStore(w http.ResponseWriter) (store.AlertStore, bool) {
	as, ok := s.Store.(store.AlertStore)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "this store does not keep alerts")
	}
	return as, ok
}

func (s *Server) alerts(w http.ResponseWriter, r *http.Request) {
	as, ok := s.alertStore(w)
	if !ok {
		return
	}
	resolved := r.URL.Query().Get("resolved")
	list, err := as.Alerts(r.Context(), resolved == "1" || resolved == "true")
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"alerts": list})
}

func (s *Server) alertHistory(w http.ResponseWriter, r *http.Request) {
	as, ok := s.alertStore(w)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	h, err := as.AlertHistory(r.Context(), limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"history": h})
}
