package colony

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Alarm fan-out cap (bee-inspired-design §10). One sting shouldn't page five
// times: a host going offline stalls its agents' runs, and each of those is
// an alert. Active alerts that share a host or an endpoint (from their own
// labels, or from the stall verdict of the run they are about) form one
// incident. The incident's root is an alert about the host or endpoint
// itself when there is one (the earliest), else the earliest alert. While
// the root is firing, notifications of the other members are suppressed
// (the Muter, audited as "grouped"); every alert is still recorded.

// Incident is a group of correlated alerts.
type Incident struct {
	ID      string        `json:"id"`   // the root alert's id
	Keys    []string      `json:"keys"` // host:<id> / endpoint:<name> shared by the members
	Root    store.Alert   `json:"root"`
	Members []store.Alert `json:"members"` // other alerts, earliest first
}

// alertKeys returns the correlation keys of an alert and whether they come
// from its own labels (it is about the host or endpoint itself).
func alertKeys(a store.Alert, stallByRun map[string]model.Stall) (keys []string, own bool) {
	for _, l := range []string{"host", "host_id"} {
		if v := a.Labels[l]; v != "" {
			keys, own = append(keys, "host:"+v), true
		}
	}
	if v := a.Labels["endpoint"]; v != "" {
		keys, own = append(keys, "endpoint:"+v), true
	}
	for _, l := range []string{"run_id", "root_id"} {
		if st, ok := stallByRun[a.Labels[l]]; ok && a.Labels[l] != "" {
			if st.HostID != "" {
				keys = append(keys, "host:"+st.HostID)
			}
			if st.Endpoint != "" {
				keys = append(keys, "endpoint:"+st.Endpoint)
			}
		}
	}
	return keys, own
}

// Incidents groups active (pending or firing) alerts into incidents of two
// or more. stalls are the current stall verdicts. Pure.
func Incidents(as []store.Alert, stalls []model.Stall) []Incident {
	stallByRun := map[string]model.Stall{}
	for _, s := range stalls {
		if s.RunID != "" {
			stallByRun[s.RunID] = s
		}
		if s.RootID != "" {
			if _, ok := stallByRun[s.RootID]; !ok {
				stallByRun[s.RootID] = s
			}
		}
	}
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if parent[x] == "" || parent[x] == x {
			return x
		}
		parent[x] = find(parent[x])
		return parent[x]
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[ra] = rb
		}
	}
	keysOf := map[string][]string{}
	own := map[string]bool{}
	byKey := map[string]string{}
	byID := map[string]store.Alert{}
	for _, a := range as {
		if a.State == store.AlertResolved {
			continue
		}
		byID[a.ID] = a
		ks, o := alertKeys(a, stallByRun)
		keysOf[a.ID], own[a.ID] = ks, o
		for _, k := range ks {
			if other, ok := byKey[k]; ok {
				union(a.ID, other)
			} else {
				byKey[k] = a.ID
			}
		}
	}
	groups := map[string][]store.Alert{}
	for id, a := range byID {
		groups[find(id)] = append(groups[find(id)], a)
	}
	var out []Incident
	for _, g := range groups {
		if len(g) < 2 {
			continue
		}
		sort.Slice(g, func(i, j int) bool {
			if own[g[i].ID] != own[g[j].ID] {
				return own[g[i].ID]
			}
			if !g[i].Since.Equal(g[j].Since) {
				return g[i].Since.Before(g[j].Since)
			}
			return g[i].ID < g[j].ID
		})
		keys := map[string]bool{}
		for _, a := range g {
			for _, k := range keysOf[a.ID] {
				keys[k] = true
			}
		}
		out = append(out, Incident{ID: g[0].ID, Keys: sortedKeys(keys), Root: g[0], Members: g[1:]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root.Since.Before(out[j].Root.Since) })
	return out
}

// IncidentsReport is the incidents view.
type IncidentsReport struct {
	Now       time.Time  `json:"now"`
	Incidents []Incident `json:"incidents"`
}

// Incidents groups the active alerts now.
func (s *Service) Incidents(ctx context.Context, now time.Time, _ time.Duration) (IncidentsReport, error) {
	rep := IncidentsReport{Now: now, Incidents: []Incident{}}
	as, err := s.Store.Alerts(ctx, false)
	if err != nil {
		return rep, err
	}
	stalls, err := s.Store.Stalls(ctx, store.StallFilter{})
	if err != nil {
		return rep, err
	}
	if inc := Incidents(as, stalls); inc != nil {
		rep.Incidents = inc
	}
	return rep, nil
}

// grouped reports the incident root that suppresses a's notification, if
// any: a is a member (not the root) of an incident whose root is firing.
func (s *Service) grouped(ctx context.Context, a store.Alert, now time.Time) (string, error) {
	rep, err := s.Incidents(ctx, now, 0)
	if err != nil {
		return "", err
	}
	for _, inc := range rep.Incidents {
		if inc.Root.ID == a.ID || inc.Root.State != store.AlertFiring {
			continue
		}
		for _, m := range inc.Members {
			if m.ID == a.ID {
				return inc.Root.ID, nil
			}
		}
	}
	return "", nil
}

func (s *Service) incidentSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Incidents(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	members := 0
	for _, inc := range rep.Incidents {
		members += len(inc.Members)
	}
	return []metrics.Sample{
		{Name: "swarmwatch_alert_incidents", Value: float64(len(rep.Incidents))},
		{Name: "swarmwatch_alert_incident_members", Value: float64(members)},
	}, nil
}
