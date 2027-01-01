package colony

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Exploration report (bee-inspired-design §5) and routing measurement
// (§22 E2). Scouts search on their own while recruits follow dances; the
// scout share rises when known sources are poor. A router that reads dance
// scores reports each routing decision (contract below); this view says
// whether exploration pays: "12% of turns this week went to non-preferred
// agents; 2 of them beat the incumbent".
//
// Live decisions: explore share, and per task class each challenger's
// success rate on its explored turns against the incumbent's rate on its
// own. Shadow decisions (E2's first two weeks): how often the router's
// shadow choice matched the agent that actually ran, and how the turns it
// would have rerouted went. Local share: the share of routed turns that ran
// on a local inference endpoint.

// Routing contract.
const (
	EventRouteDecision = "swarmwatch.route.decision"
	AttrRouteClass     = "swarmwatch.route.task_class"
	AttrRouteChosen    = "swarmwatch.route.chosen"    // agent the turn went to
	AttrRoutePreferred = "swarmwatch.route.preferred" // the incumbent (top score) at decision time
	AttrRouteExplore   = "swarmwatch.route.explore"   // "true" when chosen deliberately off the incumbent
	AttrRouteMode      = "swarmwatch.route.mode"      // live | shadow
	AttrRouteShadow    = "swarmwatch.route.shadow_choice"
)

// RouteDecision is one routing decision joined to its turn's outcome.
type RouteDecision struct {
	Class, Chosen, Preferred, Shadow, Mode string
	Explore                                bool
	Success                                float64
	Known                                  bool // the turn's outcome is measured
	Local                                  bool // the turn ran on a local endpoint
}

// Challenger is a non-incumbent agent explored in a class.
type Challenger struct {
	Agent          string  `json:"agent"`
	Turns          int     `json:"turns"`
	Known          int     `json:"known"`
	SuccessRate    float64 `json:"success_rate"` // -1 when none known
	BeatsIncumbent bool    `json:"beats_incumbent"`
}

// ClassExploration is the exploration report of one task class.
type ClassExploration struct {
	TaskClass       string       `json:"task_class"`
	Decisions       int          `json:"decisions"`
	Explored        int          `json:"explored"`
	ExploreShare    float64      `json:"explore_share"`
	Incumbent       string       `json:"incumbent"`
	IncumbentRate   float64      `json:"incumbent_success_rate"` // -1 when none known
	Challengers     []Challenger `json:"challengers"`
	ChallengersBeat int          `json:"challengers_beat"`
}

// ShadowReport is E2's shadow-mode agreement.
type ShadowReport struct {
	Decisions int     `json:"decisions"`
	Agreement float64 `json:"agreement"` // shadow choice == agent that ran; -1 when none
	// RerouteKnown / RerouteSuccess: of turns the router would have sent
	// elsewhere, how many have an outcome and how many of those succeeded
	// anyway where they ran.
	RerouteKnown   int `json:"reroute_known"`
	RerouteSuccess int `json:"reroute_success"`
}

// ExplorationSummary computes the report from decisions. Pure.
func ExplorationSummary(ds []RouteDecision) ([]ClassExploration, ShadowReport, float64) {
	type acc struct{ n, known, ok int }
	byClass := map[string][]RouteDecision{}
	var sh ShadowReport
	agree, local, live := 0, 0, 0
	for _, d := range ds {
		if d.Mode == "shadow" {
			sh.Decisions++
			if d.Shadow == d.Chosen {
				agree++
			} else if d.Known {
				sh.RerouteKnown++
				if d.Success >= 1 {
					sh.RerouteSuccess++
				}
			}
			continue
		}
		live++
		if d.Local {
			local++
		}
		byClass[d.Class] = append(byClass[d.Class], d)
	}
	sh.Agreement = -1
	if sh.Decisions > 0 {
		sh.Agreement = float64(agree) / float64(sh.Decisions)
	}
	localShare := -1.0
	if live > 0 {
		localShare = float64(local) / float64(live)
	}
	var out []ClassExploration
	for _, cls := range sortedKeys(byClass) {
		dd := byClass[cls]
		ce := ClassExploration{TaskClass: cls, Decisions: len(dd), IncumbentRate: -1, Challengers: []Challenger{}}
		prefCount := map[string]int{}
		agents := map[string]*acc{}
		for _, d := range dd {
			prefCount[d.Preferred]++
			a := agents[d.Chosen]
			if a == nil {
				a = &acc{}
				agents[d.Chosen] = a
			}
			a.n++
			if d.Known {
				a.known++
				if d.Success >= 1 {
					a.ok++
				}
			}
			if d.Explore || (d.Preferred != "" && d.Chosen != d.Preferred) {
				ce.Explored++
			}
		}
		for p, n := range prefCount {
			if p != "" && (n > prefCount[ce.Incumbent] || (n == prefCount[ce.Incumbent] && p < ce.Incumbent)) {
				ce.Incumbent = p
			}
		}
		ce.ExploreShare = float64(ce.Explored) / float64(ce.Decisions)
		rate := func(a *acc) float64 {
			if a == nil || a.known == 0 {
				return -1
			}
			return float64(a.ok) / float64(a.known)
		}
		ce.IncumbentRate = rate(agents[ce.Incumbent])
		for _, ag := range sortedKeys(agents) {
			if ag == ce.Incumbent {
				continue
			}
			a := agents[ag]
			c := Challenger{Agent: ag, Turns: a.n, Known: a.known, SuccessRate: rate(a)}
			c.BeatsIncumbent = c.SuccessRate >= 0 && ce.IncumbentRate >= 0 && c.SuccessRate > ce.IncumbentRate
			if c.BeatsIncumbent {
				ce.ChallengersBeat++
			}
			ce.Challengers = append(ce.Challengers, c)
		}
		sort.SliceStable(ce.Challengers, func(i, j int) bool { return ce.Challengers[i].Turns > ce.Challengers[j].Turns })
		out = append(out, ce)
	}
	return out, sh, localShare
}

// ExplorationReport is the exploration view.
type ExplorationReport struct {
	Since      time.Time          `json:"since"`
	Now        time.Time          `json:"now"`
	Decisions  int                `json:"decisions"`
	Classes    []ClassExploration `json:"classes"`
	Shadow     ShadowReport       `json:"shadow"`
	LocalShare float64            `json:"local_share"` // routed live turns on a local endpoint; -1 when none
}

// Exploration computes the exploration view over [now-window, now].
func (s *Service) Exploration(ctx context.Context, now time.Time, window time.Duration) (ExplorationReport, error) {
	if window <= 0 {
		window = s.cfg().Exploration.Window.Duration
	}
	since := now.Add(-window)
	rep := ExplorationReport{Since: since, Now: now, Classes: []ClassExploration{}, LocalShare: -1}
	evs, err := s.Store.EventsByName(ctx, []string{EventRouteDecision}, since, now.Add(time.Nanosecond), 0)
	if err != nil || len(evs) == 0 {
		rep.Shadow.Agreement = -1
		return rep, err
	}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: since.Add(-time.Hour), Until: now.Add(time.Nanosecond), Limit: 10000})
	if err != nil {
		return rep, err
	}
	byID := map[string]model.Turn{}
	for _, t := range turns {
		byID[t.ID] = t
	}
	var ds []RouteDecision
	for _, e := range evs {
		a := e.Attributes
		d := RouteDecision{Class: firstNonEmpty(a[AttrRouteClass], a[AttrTaskClass], ClassAny), Chosen: a[AttrRouteChosen],
			Preferred: a[AttrRoutePreferred], Shadow: a[AttrRouteShadow], Mode: firstNonEmpty(a[AttrRouteMode], "live"),
			Explore: a[AttrRouteExplore] == "true"}
		if t, ok := byID[a[rungraph.AttrTurnID]]; ok {
			d.Chosen = firstNonEmpty(d.Chosen, t.AgentName)
			d.Local = t.Endpoint != ""
			if !t.Open {
				d.Success, d.Known = turnSuccess(t.Outcome)
			}
		}
		if d.Chosen == "" {
			continue
		}
		ds = append(ds, d)
	}
	rep.Decisions = len(ds)
	cl, sh, ls := ExplorationSummary(ds)
	rep.Shadow, rep.LocalShare = sh, ls
	if cl != nil {
		rep.Classes = cl
	}
	return rep, nil
}

func (s *Service) explorationSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Exploration(ctx, now, 0)
	if err != nil || rep.Decisions == 0 {
		return nil, err
	}
	var out []metrics.Sample
	for _, c := range rep.Classes {
		out = append(out, metrics.Sample{Name: "swarmwatch_route_explore_ratio", Value: c.ExploreShare, Labels: []string{c.TaskClass}})
	}
	if rep.Shadow.Agreement >= 0 {
		out = append(out, metrics.Sample{Name: "swarmwatch_route_shadow_agreement_ratio", Value: rep.Shadow.Agreement})
	}
	if rep.LocalShare >= 0 {
		out = append(out, metrics.Sample{Name: "swarmwatch_route_local_ratio", Value: rep.LocalShare})
	}
	return out, nil
}
