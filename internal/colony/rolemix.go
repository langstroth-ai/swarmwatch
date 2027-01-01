package colony

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Role mix (bee-inspired-design §6): per agent, the share of its activity
// in each role, over time. A colony needs its castes: no reviewers, or one
// agent doing everything (a single point of failure), are alerts.
//
// Each turn takes one role, first match wins:
//
//	swarmwatch.agent.role on the turn's lifecycle events   as stated by the source (contract)
//	the turn ran a workflow stage                          stage
//	the turn produced a proposal (Ligus msg kind proposal) proposer
//	the turn made tool calls                               tool_runner
//	otherwise                                              conversation
//
// A proposal vote by an agent (swarmwatch.proposal.voter_agent on
// swarmwatch.proposal.voted, contract) is one reviewer activity for that
// agent; votes by people count toward the colony's review activity but
// belong to no agent.

// Roles.
const (
	RoleProposer     = "proposer"
	RoleReviewer     = "reviewer"
	RoleToolRunner   = "tool_runner"
	RoleStage        = "stage"
	RoleConversation = "conversation"
)

// Contract attributes.
const (
	AttrAgentRole  = "swarmwatch.agent.role"
	AttrVoterAgent = "swarmwatch.proposal.voter_agent"
	eventVoted     = "swarmwatch.proposal.voted"
)

// Activity is one unit of agent work in a role.
type Activity struct {
	Agent   string
	Role    string
	Time    time.Time
	Seconds float64
}

// RoleShare is one agent's activity in one role.
type RoleShare struct {
	Role       string  `json:"role"`
	Activities int     `json:"activities"`
	Seconds    float64 `json:"seconds"`
	Share      float64 `json:"share"` // of the agent's activities in the bucket
}

// AgentRoles is one agent's role mix in one bucket.
type AgentRoles struct {
	Agent      string      `json:"agent"`
	Activities int         `json:"activities"`
	Roles      []RoleShare `json:"roles"`
	// ColonyShare is the agent's share of all agent activity in the bucket.
	ColonyShare float64 `json:"colony_share"`
}

// RoleBucket is the role mix over one time bucket.
type RoleBucket struct {
	Start  time.Time    `json:"start"`
	End    time.Time    `json:"end"`
	Agents []AgentRoles `json:"agents"`
}

// RoleMix groups activities into buckets of width step over [since, now)
// (step 0 = one bucket). Pure.
func RoleMix(acts []Activity, since, now time.Time, step time.Duration) []RoleBucket {
	if step <= 0 || step > now.Sub(since) {
		step = now.Sub(since)
	}
	var out []RoleBucket
	for start := since; start.Before(now); start = start.Add(step) {
		end := minTime(start.Add(step), now)
		type acc struct {
			n    int
			role map[string]*RoleShare
		}
		by := map[string]*acc{}
		total := 0
		for _, a := range acts {
			if a.Time.Before(start) || !a.Time.Before(end) {
				continue
			}
			x := by[a.Agent]
			if x == nil {
				x = &acc{role: map[string]*RoleShare{}}
				by[a.Agent] = x
			}
			r := x.role[a.Role]
			if r == nil {
				r = &RoleShare{Role: a.Role}
				x.role[a.Role] = r
			}
			r.Activities++
			r.Seconds += a.Seconds
			x.n++
			total++
		}
		b := RoleBucket{Start: start, End: end, Agents: []AgentRoles{}}
		for _, ag := range sortedKeys(by) {
			x := by[ag]
			ar := AgentRoles{Agent: ag, Activities: x.n, ColonyShare: float64(x.n) / float64(total)}
			for _, rn := range sortedKeys(x.role) {
				r := *x.role[rn]
				r.Share = float64(r.Activities) / float64(x.n)
				ar.Roles = append(ar.Roles, r)
			}
			b.Agents = append(b.Agents, ar)
		}
		out = append(out, b)
	}
	return out
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// RoleMixReport is the role-mix view.
type RoleMixReport struct {
	Since   time.Time    `json:"since"`
	Now     time.Time    `json:"now"`
	Buckets []RoleBucket `json:"buckets"`
	// Total over the whole window.
	Total RoleBucket `json:"total"`
	// Colony-level review health for the alert: proposals created and
	// review activities (votes by anyone, reviewer turns) in the window.
	ProposalsCreated int     `json:"proposals_created"`
	ReviewActivities int     `json:"review_activities"`
	AgentsSeen       int     `json:"agents_seen"`
	TopAgent         string  `json:"top_agent,omitempty"`
	TopAgentShare    float64 `json:"top_agent_share"`
	TotalActivities  int     `json:"total_activities"`
}

// RoleMix computes the role-mix view over [now-window, now] with buckets
// of step (0 = one bucket).
func (s *Service) RoleMix(ctx context.Context, now time.Time, window, step time.Duration) (RoleMixReport, error) {
	c := s.cfg().RoleMix
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	rep := RoleMixReport{Since: since, Now: now, Buckets: []RoleBucket{}}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: since, Until: now, Limit: 10000})
	if err != nil {
		return rep, err
	}
	ids := map[string]bool{}
	for _, t := range turns {
		ids[t.RunID] = true
	}
	runs, err := s.Store.RunStations(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	lts, err := s.Store.LigusTurns(ctx, store.LigusFilter{Since: since.Add(-24 * time.Hour)})
	if err != nil {
		return rep, err
	}
	proposalTurn := map[string]bool{}
	for _, lt := range lts {
		if lt.MsgKind == "proposal" {
			proposalTurn[lt.MessageID] = true
		}
	}
	evs, err := s.Store.EventsByName(ctx, []string{rungraph.EventTurnTriggered, rungraph.EventTurnClaimed,
		rungraph.EventTurnCompleted, eventVoted, eventProposalCreated}, since, now, 0)
	if err != nil {
		return rep, err
	}
	stated := map[string]string{}
	var acts []Activity
	created := map[string]bool{}
	for _, e := range evs {
		switch e.Name {
		case eventVoted:
			rep.ReviewActivities++
			if a := e.Attributes[AttrVoterAgent]; a != "" {
				acts = append(acts, Activity{Agent: a, Role: RoleReviewer, Time: e.Time})
			}
		case eventProposalCreated:
			created[e.Attributes[rungraph.AttrProposalID]] = true
		default:
			if r := e.Attributes[AttrAgentRole]; r != "" && e.Attributes[rungraph.AttrTurnID] != "" {
				stated[e.Attributes[rungraph.AttrTurnID]] = r
			}
		}
	}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{Since: since})
	if err != nil {
		return rep, err
	}
	for _, p := range props {
		if p.CreatedAt.Before(now) {
			created[p.ID] = true
		}
	}
	delete(created, "")
	rep.ProposalsCreated = len(created)
	for _, t := range turns {
		if t.Open {
			continue
		}
		role := turnRole(t, stated[t.ID], runs[t.RunID], proposalTurn[t.ID])
		if role == RoleReviewer {
			rep.ReviewActivities++
		}
		var secs float64
		if !t.Start.IsZero() && t.End.After(t.Start) {
			secs = t.End.Sub(t.Start).Seconds()
		}
		acts = append(acts, Activity{Agent: firstNonEmpty(t.AgentName, runs[t.RunID].AgentName, t.RunID), Role: role,
			Time: firstNonZeroTime(t.Start, t.LastProgress, t.End), Seconds: secs})
	}
	sort.Slice(acts, func(i, j int) bool { return acts[i].Time.Before(acts[j].Time) })
	rep.Buckets = RoleMix(acts, since, now, step)
	if tot := RoleMix(acts, since, now, 0); len(tot) == 1 {
		rep.Total = tot[0]
	}
	rep.AgentsSeen = len(rep.Total.Agents)
	for _, a := range rep.Total.Agents {
		rep.TotalActivities += a.Activities
		if a.ColonyShare > rep.TopAgentShare {
			rep.TopAgent, rep.TopAgentShare = a.Agent, a.ColonyShare
		}
	}
	return rep, nil
}

func turnRole(t model.Turn, stated string, rs store.RunStation, proposal bool) string {
	switch {
	case stated != "":
		return stated
	case rs.StageID != "":
		return RoleStage
	case proposal:
		return RoleProposer
	case t.ToolCalls > 0:
		return RoleToolRunner
	}
	return RoleConversation
}

// Role-mix checks (alert.ColonyParams.Check).
const (
	CheckNoReviewers = "no_reviewers"
	CheckSingleAgent = "single_agent"
)

func (s *Service) observeRoleMix(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.RoleMix(ctx, now, r.Window.Duration, 0)
	if err != nil {
		return nil, err
	}
	switch r.Check {
	case CheckNoReviewers:
		return []alert.Observation{{Labels: map[string]string{"check": r.Check}, Value: float64(rep.ReviewActivities),
			Active: rep.ProposalsCreated >= max(1, r.MinQueued) && rep.ReviewActivities == 0,
			Summary: fmt.Sprintf("no reviewers: %d proposals opened in %s and no votes or reviewer turns", rep.ProposalsCreated,
				r.Window.Duration)}}, nil
	case CheckSingleAgent:
		if rep.AgentsSeen < 2 || rep.TotalActivities < r.MinTurns {
			return nil, nil // a solo colony is a choice, not a failure
		}
		return []alert.Observation{{Labels: map[string]string{"check": r.Check}, Value: rep.TopAgentShare,
			Active: rep.TopAgentShare >= r.Threshold,
			Summary: fmt.Sprintf("one agent doing everything: %s did %.0f%% of %d activities across %d agents in %s (single point of failure)",
				rep.TopAgent, 100*rep.TopAgentShare, rep.TotalActivities, rep.AgentsSeen, r.Window.Duration)}}, nil
	}
	return nil, fmt.Errorf("role_mix: unknown check %q", r.Check)
}

func (s *Service) roleMixSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.RoleMix(ctx, now, 0, 0)
	if err != nil {
		return nil, err
	}
	out := []metrics.Sample{
		{Name: "swarmwatch_colony_proposals_created", Value: float64(rep.ProposalsCreated)},
		{Name: "swarmwatch_colony_review_activities", Value: float64(rep.ReviewActivities)},
		{Name: "swarmwatch_colony_top_agent_share", Value: rep.TopAgentShare},
	}
	for _, a := range rep.Total.Agents {
		for _, r := range a.Roles {
			out = append(out, metrics.Sample{Name: "swarmwatch_agent_role_share", Value: r.Share, Labels: []string{a.Agent, r.Role}})
		}
	}
	return out, nil
}
