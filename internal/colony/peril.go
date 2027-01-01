package colony

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Peril stop signals (bee-inspired-design §4). A forager attacked at a
// patch stop-signals the dancers advertising that patch, so the colony
// abandons it faster than dance decay alone would. While an alert fires on
// a route (an inference endpoint, a provider, a plan window), that route is
// in peril: the peril view lists it, and the dance score of every agent
// that depends on it is held at the peril floor (default 0). A router that
// reads dance scores gets the stop signal for free, and only for the
// agents on that route.
//
// Route labels on alerts: endpoint (inference rules, metric rules on
// scraped endpoints), provider, plan (+ window). The engine's alert history
// is the route_peril event log.

// Route kinds.
const (
	RouteEndpoint = "endpoint"
	RouteProvider = "provider"
	RoutePlan     = "plan"
)

// Peril is one route in peril.
type Peril struct {
	RouteKind string    `json:"route_kind"`
	Route     string    `json:"route"`
	Rule      string    `json:"rule"`
	AlertID   string    `json:"alert_id"`
	Since     time.Time `json:"since"`
	Summary   string    `json:"summary,omitempty"`
}

// PerilsOf extracts routes in peril from firing alerts. Pure.
func PerilsOf(as []store.Alert) []Peril {
	var out []Peril
	for _, a := range as {
		if a.State != store.AlertFiring {
			continue
		}
		since := firstNonZeroTime(a.FiredAt, a.Since)
		add := func(kind, route string) {
			out = append(out, Peril{RouteKind: kind, Route: route, Rule: a.Rule, AlertID: a.ID, Since: since, Summary: a.Summary})
		}
		if v := a.Labels["endpoint"]; v != "" {
			add(RouteEndpoint, v)
		}
		if v := a.Labels["provider"]; v != "" {
			add(RouteProvider, v)
		}
		if v := a.Labels["plan"]; v != "" {
			add(RoutePlan, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RouteKind != out[j].RouteKind {
			return out[i].RouteKind < out[j].RouteKind
		}
		return out[i].Route+out[i].Rule < out[j].Route+out[j].Rule
	})
	return out
}

func (s *Service) activePerils(ctx context.Context) ([]Peril, error) {
	as, err := s.Store.Alerts(ctx, false)
	if err != nil {
		return nil, err
	}
	return PerilsOf(as), nil
}

// agentRoutes maps agent → route kind → routes it used in the window:
// endpoints of its turns, and the provider and plan of the billing
// accounts its ledger rows charged.
func (w *workData) agentRoutes(accts []model.BillingAccount) map[string]map[string]map[string]bool {
	out := map[string]map[string]map[string]bool{}
	add := func(agent, kind, route string) {
		if agent == "" || route == "" {
			return
		}
		if out[agent] == nil {
			out[agent] = map[string]map[string]bool{}
		}
		if out[agent][kind] == nil {
			out[agent][kind] = map[string]bool{}
		}
		out[agent][kind][route] = true
	}
	agentOfTurn := map[string]string{}
	for _, t := range w.turns {
		a := w.turnAgent(t)
		agentOfTurn[t.ID] = a
		add(a, RouteEndpoint, t.Endpoint)
	}
	byID := map[string]model.BillingAccount{}
	for _, a := range accts {
		byID[a.ID] = a
	}
	for _, r := range w.rows {
		agent := firstNonEmpty(agentOfTurn[r.TurnID], r.AgentName)
		acct, ok := byID[r.BillingAccountID]
		if !ok {
			continue
		}
		add(agent, RouteProvider, acct.Provider)
		add(agent, RoutePlan, acct.Plan)
	}
	return out
}

// ApplyPerils holds the score of every cell whose agent depends on a route
// in peril at floor. Pure (mutates cells).
func ApplyPerils(cells []DanceCell, perils []Peril, routes map[string]map[string]map[string]bool, floor float64) {
	for i := range cells {
		c := &cells[i]
		for _, p := range perils {
			if routes[c.Agent][p.RouteKind][p.Route] {
				c.Peril = append(c.Peril, p)
			}
		}
		if len(c.Peril) > 0 {
			raw := c.Score
			c.RawScore = &raw
			c.Score = floor
		}
	}
}

// PerilReport is the peril view: routes in peril now and the peril log.
type PerilReport struct {
	Now    time.Time `json:"now"`
	Active []Peril   `json:"active"`
	// History is the route_peril log: firing and resolved transitions of
	// alerts with a route label, newest first.
	History []PerilEvent `json:"history"`
}

// PerilEvent is one route_peril transition.
type PerilEvent struct {
	RouteKind string    `json:"route_kind"`
	Route     string    `json:"route"`
	Rule      string    `json:"rule"`
	State     string    `json:"state"` // firing = peril starts, resolved = ends
	At        time.Time `json:"at"`
}

// Perils lists routes in peril and the recent peril log.
func (s *Service) Perils(ctx context.Context, now time.Time, _ time.Duration) (PerilReport, error) {
	rep := PerilReport{Now: now, Active: []Peril{}, History: []PerilEvent{}}
	var err error
	if rep.Active, err = s.activePerils(ctx); err != nil {
		return rep, err
	}
	if rep.Active == nil {
		rep.Active = []Peril{}
	}
	hist, err := s.Store.AlertHistory(ctx, 500)
	if err != nil {
		return rep, err
	}
	for _, h := range hist {
		if h.State != store.AlertFiring && h.State != store.AlertResolved {
			continue
		}
		for _, k := range []string{RouteEndpoint, RouteProvider, RoutePlan} {
			if v := h.Labels[k]; v != "" {
				rep.History = append(rep.History, PerilEvent{RouteKind: k, Route: v, Rule: h.Rule, State: string(h.State), At: h.At})
			}
		}
	}
	return rep, nil
}

func (s *Service) perilSamples(ctx context.Context, _ time.Time) ([]metrics.Sample, error) {
	ps, err := s.activePerils(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[[2]string]bool{}
	var out []metrics.Sample
	for _, p := range ps {
		k := [2]string{p.RouteKind, p.Route}
		if !seen[k] {
			seen[k] = true
			out = append(out, metrics.Sample{Name: "swarmwatch_route_peril", Value: 1, Labels: []string{p.RouteKind, p.Route}})
		}
	}
	return out, nil
}
