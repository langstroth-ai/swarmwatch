package api

// Colony endpoints (docs/brand/bee-inspired-design.md, the [sw] features;
// computed by internal/colony). All read-only unless noted:
//
//	GET /api/v1/colony/tremble?window=24h      hand-off wait per station, tremble indicator, queues (§3)
//	GET /api/v1/colony/dance?window=720h       dance scores per agent × task class from measured outcomes (§2)
//	GET /api/v1/colony/handoffs?window=720h    hand-off matrix: count, upstream/downstream success, added cost (§2)
//	GET /api/v1/colony/roles?window=168h&bucket=24h   role mix per agent over time (§6)
//	GET /api/v1/colony/stigmergy?window=24h    inferred stigmergic edges (§8; evidence inferred, render dashed)
//	GET /api/v1/colony/queenright?window=1h    coordinator lease freshness, split brain and broadcast reach (§9)
//	GET /api/v1/colony/guard?window=24h&bucket=1h   boundary decisions by gate and source, nestmate false-reject trend (§11)
//	GET /api/v1/colony/drift?window=24h        agents in new territory, hosts serving unbound workspaces (§11)
//	GET /api/v1/colony/bands?window=24h        homeostasis bands: time in band, current excursion (§13)
//	GET /api/v1/colony/efficiency?window=168h  useful work per unit of each billing model's binding constraint (§15, E5)
//	GET /api/v1/colony/stores                  winter stores: when each plan window and the monthly budget run out (§15)
//	GET /api/v1/colony/nuc?window=168h         occupancy signals and the suggested deployment tier (§18)
//	GET /api/v1/colony/decisions?window=720h   proposal-set decision telemetry: quorum, herding, agreement, reverts (§1, E1)
//	GET /api/v1/colony/perils                  routes in peril now and the route_peril log (§4)
//	GET /api/v1/colony/incidents               active alerts grouped by shared host or endpoint (§10 fan-out cap)
//	GET /api/v1/colony/hygiene?window=168h     hygiene panel per workspace (§12)
//	GET /api/v1/colony/marginal?window=24h     cumulative output vs cost per long run, flagged past the patch (§15)
//	GET /api/v1/colony/slack?window=1h         headroom per endpoint, host and plan window, tight or loose (§17)
//	GET /api/v1/colony/exploration?window=168h exploration share, challengers vs incumbent, shadow agreement, local share (§5, E2)
//	GET /api/v1/colony/parcels?window=720h     receivers' first turns with vs without a context parcel (§7)
//	GET /api/v1/colony/damage?window=168h      outcomes of work started in vs out of each band (§13 delayed damage)
//	GET  /api/v1/colony/inspection             the eight inspection tiles, and changes since the last logged inspection (§16)
//	GET  /api/v1/colony/inspections            the inspection log
//	POST /api/v1/colony/inspections            record one: {"note": "..."} snapshots the tiles
//	GET    /api/v1/colony/smoker               smoker windows (active, recent) and their audit trail (§10)
//	POST   /api/v1/colony/smoker               open one: {"hosts":[..],"endpoints":[..],"rules":[..],"reason":"..","duration":"90m"}
//	DELETE /api/v1/colony/smoker/{id}          end one early
//
// Durations are Go durations ("90m", "24h").

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
)

// ColonyAPI serves the colony endpoints.
type ColonyAPI struct {
	Svc *colony.Service
}

type colonyHandlers struct {
	*ColonyAPI
	s *Server
}

func (c *ColonyAPI) register(mux *http.ServeMux, s *Server) {
	if c == nil || c.Svc == nil {
		return
	}
	h := &colonyHandlers{ColonyAPI: c, s: s}
	for _, r := range h.routes() {
		mux.HandleFunc(r.pattern, r.fn)
	}
}

type colonyRoute struct {
	pattern string
	fn      http.HandlerFunc
}

func (h *colonyHandlers) routes() []colonyRoute {
	return []colonyRoute{
		{"GET /api/v1/colony/tremble", windowed(h, h.Svc.Tremble)},
		{"GET /api/v1/colony/dance", windowed(h, h.Svc.DanceFloor)},
		{"GET /api/v1/colony/handoffs", windowed(h, h.Svc.Handoffs)},
		{"GET /api/v1/colony/roles", bucketed(h, h.Svc.RoleMix)},
		{"GET /api/v1/colony/stigmergy", windowed(h, h.Svc.Stigmergy)},
		{"GET /api/v1/colony/queenright", windowed(h, h.Svc.Queenright)},
		{"GET /api/v1/colony/guard", bucketed(h, h.Svc.Guard)},
		{"GET /api/v1/colony/drift", windowed(h, h.Svc.Drift)},
		{"GET /api/v1/colony/bands", windowed(h, h.Svc.Homeostasis)},
		{"GET /api/v1/colony/efficiency", windowed(h, h.Svc.Efficiency)},
		{"GET /api/v1/colony/stores", windowed(h, h.Svc.Stores)},
		{"GET /api/v1/colony/nuc", windowed(h, h.Svc.Nuc)},
		{"GET /api/v1/colony/decisions", windowed(h, h.Svc.Decisions)},
		{"GET /api/v1/colony/perils", windowed(h, h.Svc.Perils)},
		{"GET /api/v1/colony/incidents", windowed(h, h.Svc.Incidents)},
		{"GET /api/v1/colony/hygiene", windowed(h, h.Svc.Hygiene)},
		{"GET /api/v1/colony/marginal", windowed(h, h.Svc.MarginalValue)},
		{"GET /api/v1/colony/slack", windowed(h, h.Svc.Slack)},
		{"GET /api/v1/colony/exploration", windowed(h, h.Svc.Exploration)},
		{"GET /api/v1/colony/parcels", windowed(h, h.Svc.Parcels)},
		{"GET /api/v1/colony/damage", windowed(h, h.Svc.Damage)},
		{"GET /api/v1/colony/inspection", windowed(h, h.Svc.Inspection)},
		{"GET /api/v1/colony/inspections", windowed(h, h.Svc.InspectionLog)},
		{"POST /api/v1/colony/inspections", h.recordInspection},
		{"GET /api/v1/colony/smoker", windowed(h, h.Svc.Smoker)},
		{"POST /api/v1/colony/smoker", h.openSmoker},
		{"DELETE /api/v1/colony/smoker/{id}", h.endSmoker},
	}
}

// window reads a duration query parameter (0 when absent).
func (h *colonyHandlers) window(w http.ResponseWriter, r *http.Request, name string) (time.Duration, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, true
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || d > maxWindow {
		writeErr(w, http.StatusBadRequest, "bad "+name)
		return 0, false
	}
	return d, true
}

func (h *colonyHandlers) now() time.Time {
	if h.Svc.Now != nil {
		return h.Svc.Now()
	}
	return time.Now()
}

// windowed serves a view computed at now over an optional ?window=.
func windowed[T any](h *colonyHandlers, f func(ctx context.Context, now time.Time, window time.Duration) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		win, ok := h.window(w, r, "window")
		if !ok {
			return
		}
		v, err := f(r.Context(), h.now(), win)
		if err != nil {
			h.s.fail(w, err)
			return
		}
		writeJSON(w, v)
	}
}

func (h *colonyHandlers) openSmoker(w http.ResponseWriter, r *http.Request) {
	var req colony.SmokerRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request body")
		return
	}
	win, err := h.Svc.OpenSmoker(r.Context(), req, h.now())
	if errors.Is(err, colony.ErrBadSmoker) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		h.s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(win)
}

func (h *colonyHandlers) endSmoker(w http.ResponseWriter, r *http.Request) {
	if err := h.Svc.EndSmoker(r.Context(), r.PathValue("id"), h.now()); err != nil {
		h.s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Bucket bounds: a tiny bucket over a wide window would allocate or loop
// over trillions of buckets.
const (
	minBucket  = time.Minute
	maxBuckets = 1000
	maxWindow  = 366 * 24 * time.Hour // also bounds the default-bucket count
)

// bucketed serves a view over an optional ?window= with trend buckets of
// ?bucket=.
func bucketed[T any](h *colonyHandlers, f func(ctx context.Context, now time.Time, window, bucket time.Duration) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		win, ok := h.window(w, r, "window")
		if !ok {
			return
		}
		step, ok := h.window(w, r, "bucket")
		if !ok {
			return
		}
		if step > 0 && (step < minBucket || (win > 0 && win/step > maxBuckets)) {
			writeErr(w, http.StatusBadRequest, "bucket too small for the window")
			return
		}
		v, err := f(r.Context(), h.now(), win, step)
		if err != nil {
			h.s.fail(w, err)
			return
		}
		writeJSON(w, v)
	}
}

func (h *colonyHandlers) recordInspection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Note string `json:"note"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request body")
		return
	}
	in, err := h.Svc.RecordInspection(r.Context(), req.Note, h.now())
	if err != nil {
		h.s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(in)
}
