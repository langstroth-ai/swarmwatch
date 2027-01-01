package colony

import (
	"context"
	"fmt"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Nuc mode (bee-inspired-design §18). A nucleus colony is easier to keep
// warm and defend than a full box; beekeepers add boxes on an occupancy
// signal, slightly ahead of demand. The single local binary is the nuc.
// This view reports the occupancy signals and, only when they say so,
// suggests the next box: hub mode, then the Helm chart. It suggests; it
// never changes anything.
//
//	hosts      distinct hosts seen (turns, host heartbeats, Ligus host registry) in the window
//	humans     distinct people (hashed identity attributes: user.id, user.email, enduser.id), never shown
//	turns/h    average completed turns per hour over the window
//	sessions   distinct sessions (runtime sessions, Ligus chats) in the window

// Deployment tiers.
const (
	TierNuc  = "nuc"  // single local binary
	TierHub  = "hub"  // one hub for several machines (phase 2)
	TierHelm = "helm" // Kubernetes (phase 3)
)

// Occupancy is the nuc view.
type Occupancy struct {
	Since        time.Time `json:"since"`
	Now          time.Time `json:"now"`
	Hosts        int       `json:"hosts"`
	Humans       int       `json:"humans"`
	TurnsPerHour float64   `json:"turns_per_hour"`
	Sessions     int       `json:"sessions"`
	// Suggest is the tier the signals call for; Reasons say which signal
	// crossed which threshold. TierNuc with no reasons = stay small.
	Suggest string   `json:"suggest"`
	Reasons []string `json:"reasons,omitempty"`
}

// Suggest picks the tier for the signals. Pure.
func (o Occupancy) suggest(c NucConfig) Occupancy {
	o.Suggest, o.Reasons = TierNuc, nil
	check := func(tier string, th NucThresholds) {
		var rs []string
		if th.Hosts > 0 && o.Hosts >= th.Hosts {
			rs = append(rs, fmt.Sprintf("%d hosts (≥ %d)", o.Hosts, th.Hosts))
		}
		if th.Humans > 0 && o.Humans >= th.Humans {
			rs = append(rs, fmt.Sprintf("%d people (≥ %d)", o.Humans, th.Humans))
		}
		if th.TurnsPerHour > 0 && o.TurnsPerHour >= th.TurnsPerHour {
			rs = append(rs, fmt.Sprintf("%.0f turns/h sustained (≥ %.0f)", o.TurnsPerHour, th.TurnsPerHour))
		}
		if len(rs) > 0 && o.Suggest != TierHelm {
			o.Suggest, o.Reasons = tier, rs
		}
	}
	check(TierHub, c.Hub)
	check(TierHelm, c.Helm)
	return o
}

// Nuc computes occupancy over [now-window, now].
func (s *Service) Nuc(ctx context.Context, now time.Time, window time.Duration) (Occupancy, error) {
	c := s.cfg().Nuc
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	o := Occupancy{Since: since, Now: now}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: since, Until: now, Limit: 10000})
	if err != nil {
		return o, err
	}
	hosts, sessions := map[string]bool{}, map[string]bool{}
	done := 0
	for _, t := range turns {
		if t.HostID != "" {
			hosts[t.HostID] = true
		}
		sessions[t.Runtime+"|"+t.SessionID] = true
		if !t.Open {
			done++
		}
	}
	ow, err := s.Store.OpenWork(ctx)
	if err != nil {
		return o, err
	}
	for _, h := range ow.Hosts {
		if !h.LastSeen.Before(since) {
			hosts[h.HostID] = true
		}
	}
	lh, err := s.Store.LigusHosts(ctx, "")
	if err != nil {
		return o, err
	}
	for _, h := range lh {
		if !h.Removed && !h.LastSeen.Before(since) {
			hosts[h.ID] = true
		}
	}
	humans := map[string]bool{}
	for _, k := range []string{"user.id", "user.email", "enduser.id", "enduser.pseudo.id"} {
		vs, err := s.Store.RunAttrValues(ctx, k, since)
		if err != nil {
			return o, err
		}
		for _, v := range vs {
			humans[v] = true
		}
	}
	o.Hosts, o.Humans, o.Sessions = len(hosts), len(humans), len(sessions)
	o.TurnsPerHour = float64(done) / window.Hours()
	return o.suggest(c), nil
}

func (s *Service) nucSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	o, err := s.Nuc(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	return []metrics.Sample{
		{Name: "swarmwatch_occupancy", Value: float64(o.Hosts), Labels: []string{"hosts"}},
		{Name: "swarmwatch_occupancy", Value: float64(o.Humans), Labels: []string{"humans"}},
		{Name: "swarmwatch_occupancy", Value: o.TurnsPerHour, Labels: []string{"turns_per_hour"}},
		{Name: "swarmwatch_occupancy", Value: float64(o.Sessions), Labels: []string{"sessions"}},
	}, nil
}
