package colony

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Drift detection (bee-inspired-design §11): foragers that enter the wrong
// hive. Flags, over the window:
//
//	new_workspace  an agent with history acting in a workspace it never acted in before
//	new_repo       an agent with history changing a repository (swarmwatch.repo.key) it never touched before
//	unbound_host   a host serving turns in a workspace it is not registered in
//
// An agent with no history at all is new, not drifting, and is not flagged.

// Drift kinds.
const (
	DriftNewWorkspace = "new_workspace"
	DriftNewRepo      = "new_repo"
	DriftUnboundHost  = "unbound_host"
)

// Presence is one sighting of an agent (and the host serving it) in a
// territory (workspace or repo).
type Presence struct {
	Agent     string
	Host      string
	Kind      string // workspace | repo
	Territory string
	Workspace string // for repo sightings, when known
	Time      time.Time
}

// DriftItem is one drift finding.
type DriftItem struct {
	Kind      string    `json:"kind"`
	Agent     string    `json:"agent,omitempty"`
	Host      string    `json:"host,omitempty"`
	Workspace string    `json:"workspace,omitempty"`
	Repo      string    `json:"repo,omitempty"` // opaque repo key
	FirstSeen time.Time `json:"first_seen"`
	Count     int       `json:"count"`
}

// DetectDrift finds drift among sightings in [since, now): history is
// everything before since. bound maps workspace → registered hosts; a
// workspace absent from bound is not checked for hosts (its registry is
// unknown). Pure.
func DetectDrift(ps []Presence, bound map[string]map[string]bool, since, now time.Time) []DriftItem {
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].Time.Before(ps[j].Time) })
	hist := map[string]bool{}        // agent
	histTerr := map[[3]string]bool{} // agent, kind, territory
	for _, p := range ps {
		if p.Time.Before(since) {
			hist[p.Agent] = true
			histTerr[[3]string{p.Agent, p.Kind, p.Territory}] = true
		}
	}
	by := map[[4]string]*DriftItem{}
	add := func(k [4]string, it DriftItem) {
		if x := by[k]; x != nil {
			x.Count++
			return
		}
		it.Count = 1
		by[k] = &it
	}
	for _, p := range ps {
		if p.Time.Before(since) || !p.Time.Before(now) {
			continue
		}
		if hist[p.Agent] && !histTerr[[3]string{p.Agent, p.Kind, p.Territory}] {
			if p.Kind == "workspace" {
				add([4]string{DriftNewWorkspace, p.Agent, p.Territory}, DriftItem{Kind: DriftNewWorkspace, Agent: p.Agent,
					Workspace: p.Territory, FirstSeen: p.Time})
			} else {
				add([4]string{DriftNewRepo, p.Agent, p.Territory}, DriftItem{Kind: DriftNewRepo, Agent: p.Agent, Repo: p.Territory,
					Workspace: p.Workspace, FirstSeen: p.Time})
			}
		}
		if p.Kind == "workspace" && p.Host != "" {
			if hosts, known := bound[p.Territory]; known && !hosts[p.Host] {
				add([4]string{DriftUnboundHost, p.Host, p.Territory}, DriftItem{Kind: DriftUnboundHost, Agent: p.Agent, Host: p.Host,
					Workspace: p.Territory, FirstSeen: p.Time})
			}
		}
	}
	out := make([]DriftItem, 0, len(by))
	for _, it := range by {
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FirstSeen.Equal(out[j].FirstSeen) {
			return out[i].FirstSeen.Before(out[j].FirstSeen)
		}
		return out[i].Kind+out[i].Agent+out[i].Host < out[j].Kind+out[j].Agent+out[j].Host
	})
	return out
}

// DriftReport is the drift view.
type DriftReport struct {
	Since time.Time   `json:"since"`
	Now   time.Time   `json:"now"`
	Items []DriftItem `json:"items"`
}

// Drift computes drift over [now-window, now] against Drift.History.
func (s *Service) Drift(ctx context.Context, now time.Time, window time.Duration) (DriftReport, error) {
	c := s.cfg().Drift
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	from := since.Add(-c.History.Duration)
	rep := DriftReport{Since: since, Now: now, Items: []DriftItem{}}
	turns, err := s.Store.LigusTurns(ctx, store.LigusFilter{Since: from})
	if err != nil {
		return rep, err
	}
	var ps []Presence
	for _, t := range turns {
		agent := firstNonEmpty(t.AgentName, t.AgentID)
		if agent == "" || t.WorkspaceID == "" {
			continue
		}
		ps = append(ps, Presence{Agent: agent, Host: t.HostID, Kind: "workspace", Territory: t.WorkspaceID,
			Time: firstNonZeroTime(t.ClaimedAt, t.CreatedAt)})
	}
	evs, err := s.Store.EventsByName(ctx, []string{EventTouch}, from, now, 0)
	if err != nil {
		return rep, err
	}
	ids := map[string]bool{}
	for _, e := range evs {
		if e.RunID != "" {
			ids[e.RunID] = true
		}
	}
	runs, err := s.Store.RunStations(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	for _, e := range evs {
		repo := e.Attributes[AttrRepoKey]
		agent := runs[e.RunID].AgentName
		if repo == "" || agent == "" {
			continue
		}
		ps = append(ps, Presence{Agent: agent, Kind: "repo", Territory: repo, Time: e.Time})
	}
	hosts, err := s.Store.LigusHosts(ctx, "")
	if err != nil {
		return rep, err
	}
	bound := map[string]map[string]bool{}
	for _, h := range hosts {
		if bound[h.WorkspaceID] == nil {
			bound[h.WorkspaceID] = map[string]bool{}
		}
		if !h.Removed {
			bound[h.WorkspaceID][h.ID] = true
		}
	}
	rep.Items = DetectDrift(ps, bound, since, now)
	return rep, nil
}

func (s *Service) observeDrift(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.Drift(ctx, now, r.Window.Duration)
	if err != nil {
		return nil, err
	}
	var out []alert.Observation
	for _, it := range rep.Items {
		if (r.Check == DriftUnboundHost) != (it.Kind == DriftUnboundHost) {
			continue
		}
		l := map[string]string{"kind": it.Kind, "workspace": it.Workspace}
		var sum string
		switch it.Kind {
		case DriftUnboundHost:
			l["host"] = it.Host
			sum = fmt.Sprintf("host %s served %d turn(s) in workspace %s it is not registered in (agent %s)", it.Host, it.Count,
				it.Workspace, orDash(it.Agent))
		case DriftNewRepo:
			l["agent"], l["repo"] = it.Agent, it.Repo
			sum = fmt.Sprintf("agent %s changed a repository it never touched before (%d change(s))", it.Agent, it.Count)
		default:
			l["agent"] = it.Agent
			sum = fmt.Sprintf("agent %s acted in workspace %s for the first time (%d turn(s))", it.Agent, it.Workspace, it.Count)
		}
		out = append(out, alert.Observation{Labels: l, Value: float64(it.Count), Active: true, Summary: sum})
	}
	return out, nil
}

func (s *Service) driftSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Drift(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	n := map[string]float64{DriftNewWorkspace: 0, DriftNewRepo: 0, DriftUnboundHost: 0}
	for _, it := range rep.Items {
		n[it.Kind]++
	}
	var out []metrics.Sample
	for _, k := range sortedKeys(n) {
		out = append(out, metrics.Sample{Name: "swarmwatch_drift_findings", Value: n[k], Labels: []string{k}})
	}
	return out, nil
}
