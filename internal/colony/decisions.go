package colony

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Decision telemetry (bee-inspired-design §1, §22 E1). A swarm chooses a
// nest by independent scouting of several sites, quorum at one site, and
// stop signals between rival dancers. Ligus 2.1 proposal sets (several
// alternatives answering one question, assessed independently, an agent
// quorum, then the human's call) are modelled as a set node with
// `alternative` children and `stop` edges, and measured:
//
//	time to quorum      set opened → an alternative reached the agent quorum ("piping")
//	time to decision    set opened → decided
//	alternatives        how many were explored
//	herding             the winner was the first alternative proposed
//	agreement           the human's winner is the agents' front-runner (first to quorum)
//	reverted            the winner was reverted later (decision accuracy)
//
// Events (docs/spike/colony-contracts.md): swarmwatch.proposal_set.opened,
// .quorum, .stopped, .decided, and swarmwatch.proposal.created carrying
// swarmwatch.proposal.set_id. Reverts come from WS7 revert outcomes or
// swarmwatch.proposal.reverted events.

// Decision contract.
const (
	EventSetOpened      = "swarmwatch.proposal_set.opened"
	EventSetQuorum      = "swarmwatch.proposal_set.quorum"
	EventSetStopped     = "swarmwatch.proposal_set.stopped"
	EventSetDecided     = "swarmwatch.proposal_set.decided"
	EventProposalRevert = "swarmwatch.proposal.reverted"
	AttrSetID           = "swarmwatch.proposal.set_id"
	AttrSetWinner       = "swarmwatch.proposal_set.winner"     // decided: winning proposal id ("" = none chosen)
	AttrSetQuorumK      = "swarmwatch.proposal_set.quorum_k"   // opened: agent quorum
	AttrStoppedBy       = "swarmwatch.proposal_set.stopped_by" // stopped: proposal id whose support stopped this one
)

// Alternative is one proposal in a set.
type Alternative struct {
	ProposalID string    `json:"proposal_id"`
	RunID      string    `json:"run_id,omitempty"`
	Created    time.Time `json:"created"`
	Order      int       `json:"order"` // 1 = first proposed
	QuorumAt   time.Time `json:"quorum_at,omitzero"`
	StoppedAt  time.Time `json:"stopped_at,omitzero"`
	StoppedBy  string    `json:"stopped_by,omitempty"`
}

// Decision is one proposal set.
type Decision struct {
	SetID        string        `json:"set_id"`
	Opened       time.Time     `json:"opened"`
	QuorumK      string        `json:"quorum_k,omitempty"`
	Alternatives []Alternative `json:"alternatives"`
	Decided      time.Time     `json:"decided,omitzero"`
	Winner       string        `json:"winner,omitempty"`
	FrontRunner  string        `json:"front_runner,omitempty"` // first alternative to reach quorum
	// TimeToQuorumMS / TimeToDecisionMS are -1 until they happen.
	TimeToQuorumMS   int64        `json:"time_to_quorum_ms"`
	TimeToDecisionMS int64        `json:"time_to_decision_ms"`
	FirstWon         bool         `json:"first_won"`
	Agreement        *bool        `json:"agreement,omitempty"` // nil when no front-runner or no winner
	Reverted         bool         `json:"reverted"`
	Edges            []model.Edge `json:"edges"`
}

// DecisionSummary aggregates decided sets.
type DecisionSummary struct {
	Sets    int `json:"sets"`
	Decided int `json:"decided"`
	// Over decided sets with at least two alternatives:
	Contested        int     `json:"contested"`
	MeanAlternatives float64 `json:"mean_alternatives"`
	HerdingRate      float64 `json:"herding_rate"`   // first-proposed won; -1 when none contested
	AgreementRate    float64 `json:"agreement_rate"` // human agreed with the agents' front-runner; -1 when none
	RevertRate       float64 `json:"revert_rate"`    // over decided sets with a winner; -1 when none
	MedianQuorumMS   int64   `json:"median_time_to_quorum_ms"`
	MedianDecisionMS int64   `json:"median_time_to_decision_ms"`
}

// Decisions folds proposal-set events into decisions. reverted holds
// reverted proposal ids; runOf maps proposal → run. Pure.
func Decisions(evs []store.ColonyEvent, reverted map[string]bool, runOf map[string]string) []Decision {
	by := map[string]*Decision{}
	alt := map[string]map[string]*Alternative{}
	get := func(id string) *Decision {
		d := by[id]
		if d == nil {
			d = &Decision{SetID: id, TimeToQuorumMS: -1, TimeToDecisionMS: -1}
			by[id], alt[id] = d, map[string]*Alternative{}
		}
		return d
	}
	getAlt := func(set, p string) *Alternative {
		a := alt[set][p]
		if a == nil {
			a = &Alternative{ProposalID: p, RunID: runOf[p]}
			alt[set][p] = a
		}
		return a
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].Time.Before(evs[j].Time) })
	for _, e := range evs {
		set, p := e.Attributes[AttrSetID], e.Attributes[rungraph.AttrProposalID]
		if set == "" {
			continue
		}
		d := get(set)
		switch e.Name {
		case EventSetOpened:
			d.Opened, d.QuorumK = e.Time, e.Attributes[AttrSetQuorumK]
		case eventProposalCreated:
			if p != "" {
				a := getAlt(set, p)
				a.Created = e.Time
				if a.RunID == "" {
					a.RunID = e.RunID
				}
			}
		case EventSetQuorum:
			if p != "" {
				if a := getAlt(set, p); a.QuorumAt.IsZero() {
					a.QuorumAt = e.Time
				}
			}
		case EventSetStopped:
			if p != "" {
				a := getAlt(set, p)
				a.StoppedAt, a.StoppedBy = e.Time, e.Attributes[AttrStoppedBy]
			}
		case EventSetDecided:
			d.Decided, d.Winner = e.Time, e.Attributes[AttrSetWinner]
		}
	}
	out := make([]Decision, 0, len(by))
	for id, d := range by {
		as := make([]Alternative, 0, len(alt[id]))
		for _, a := range alt[id] {
			as = append(as, *a)
		}
		sort.Slice(as, func(i, j int) bool {
			if !as[i].Created.Equal(as[j].Created) {
				return as[i].Created.Before(as[j].Created)
			}
			return as[i].ProposalID < as[j].ProposalID
		})
		var firstQ time.Time
		for i := range as {
			as[i].Order = i + 1
			if q := as[i].QuorumAt; !q.IsZero() && (firstQ.IsZero() || q.Before(firstQ)) {
				firstQ, d.FrontRunner = q, as[i].ProposalID
			}
		}
		if d.Opened.IsZero() && len(as) > 0 {
			d.Opened = as[0].Created
		}
		d.Alternatives = as
		if !firstQ.IsZero() {
			d.TimeToQuorumMS = max(firstQ.Sub(d.Opened).Milliseconds(), 0)
		}
		if !d.Decided.IsZero() {
			d.TimeToDecisionMS = max(d.Decided.Sub(d.Opened).Milliseconds(), 0)
		}
		if d.Winner != "" {
			d.FirstWon = len(as) > 0 && as[0].ProposalID == d.Winner
			d.Reverted = reverted[d.Winner]
			if d.FrontRunner != "" {
				ag := d.FrontRunner == d.Winner
				d.Agreement = &ag
			}
		}
		node := "set:" + id
		d.Edges = []model.Edge{}
		for _, a := range as {
			to := firstNonEmpty(a.RunID, "proposal:"+a.ProposalID)
			d.Edges = append(d.Edges, model.Edge{From: node, To: to, Kind: model.EdgeAlternative, Evidence: model.EvidenceExplicit,
				Confidence: 1, Reason: "alternative " + a.ProposalID, ReadyAt: a.Created})
			if !a.StoppedAt.IsZero() {
				from := node
				if a.StoppedBy != "" {
					from = firstNonEmpty(runOf[a.StoppedBy], alt[id][a.StoppedBy].runOr(a.StoppedBy))
				}
				d.Edges = append(d.Edges, model.Edge{From: from, To: to, Kind: model.EdgeStop, Evidence: model.EvidenceExplicit,
					Confidence: 1, Reason: "stop signal on " + a.ProposalID, ClaimedAt: a.StoppedAt})
			}
		}
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Opened.Equal(out[j].Opened) {
			return out[i].Opened.Before(out[j].Opened)
		}
		return out[i].SetID < out[j].SetID
	})
	return out
}

func (a *Alternative) runOr(p string) string {
	if a == nil || a.RunID == "" {
		return "proposal:" + p
	}
	return a.RunID
}

// Summarize aggregates decisions. Pure.
func Summarize(ds []Decision) DecisionSummary {
	s := DecisionSummary{Sets: len(ds), HerdingRate: -1, AgreementRate: -1, RevertRate: -1}
	var alts, first, agreeN, agree, winners, rev int
	var qs, dsMS []int64
	for _, d := range ds {
		if d.TimeToQuorumMS >= 0 {
			qs = append(qs, d.TimeToQuorumMS)
		}
		if d.Decided.IsZero() {
			continue
		}
		s.Decided++
		dsMS = append(dsMS, d.TimeToDecisionMS)
		if d.Winner != "" {
			winners++
			if d.Reverted {
				rev++
			}
		}
		if d.Agreement != nil {
			agreeN++
			if *d.Agreement {
				agree++
			}
		}
		if len(d.Alternatives) >= 2 {
			s.Contested++
			alts += len(d.Alternatives)
			if d.FirstWon {
				first++
			}
		}
	}
	if s.Contested > 0 {
		s.MeanAlternatives = float64(alts) / float64(s.Contested)
		s.HerdingRate = float64(first) / float64(s.Contested)
	}
	if agreeN > 0 {
		s.AgreementRate = float64(agree) / float64(agreeN)
	}
	if winners > 0 {
		s.RevertRate = float64(rev) / float64(winners)
	}
	s.MedianQuorumMS, s.MedianDecisionMS = percentile(qs, 50), percentile(dsMS, 50)
	return s
}

// DecisionsReport is the decision telemetry view.
type DecisionsReport struct {
	Since     time.Time       `json:"since"`
	Now       time.Time       `json:"now"`
	Summary   DecisionSummary `json:"summary"`
	Decisions []Decision      `json:"decisions"`
}

// Decisions computes the decision view for sets opened in [now-window, now].
func (s *Service) Decisions(ctx context.Context, now time.Time, window time.Duration) (DecisionsReport, error) {
	if window <= 0 {
		window = s.cfg().Decisions.Window.Duration
	}
	since := now.Add(-window)
	rep := DecisionsReport{Since: since, Now: now, Decisions: []Decision{}}
	evs, err := s.Store.EventsByName(ctx, []string{EventSetOpened, EventSetQuorum, EventSetStopped, EventSetDecided,
		eventProposalCreated, EventProposalRevert}, since, now.Add(time.Nanosecond), 0)
	if err != nil {
		return rep, err
	}
	reverted := map[string]bool{}
	var setEvs []store.ColonyEvent
	for _, e := range evs {
		if e.Name == EventProposalRevert {
			reverted[e.Attributes[rungraph.AttrProposalID]] = true
			continue
		}
		setEvs = append(setEvs, e)
	}
	outs, err := s.Store.LiveOutcomes(ctx, since)
	if err != nil {
		return rep, err
	}
	for _, o := range outs {
		if o.SubjectKind == "proposal" && o.Kind == calibrate.SignalRevert && !o.Success {
			reverted[o.SubjectID] = true
		}
	}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{Since: since})
	if err != nil {
		return rep, err
	}
	runOf := map[string]string{}
	for _, p := range props {
		runOf[p.ID] = p.RunID
	}
	rep.Decisions = Decisions(setEvs, reverted, runOf)
	rep.Summary = Summarize(rep.Decisions)
	return rep, nil
}

func (s *Service) decisionSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Decisions(ctx, now, 0)
	if err != nil || rep.Summary.Sets == 0 {
		return nil, err
	}
	sm := rep.Summary
	out := []metrics.Sample{
		{Name: "swarmwatch_decision_sets", Value: float64(sm.Decided), Labels: []string{"decided"}},
		{Name: "swarmwatch_decision_sets", Value: float64(sm.Sets - sm.Decided), Labels: []string{"open"}},
		{Name: "swarmwatch_decision_time_to_quorum_seconds", Value: float64(sm.MedianQuorumMS) / 1000},
		{Name: "swarmwatch_decision_time_to_decision_seconds", Value: float64(sm.MedianDecisionMS) / 1000},
	}
	for _, r := range []struct {
		name string
		v    float64
	}{{"herding", sm.HerdingRate}, {"agreement", sm.AgreementRate}, {"revert", sm.RevertRate}} {
		if r.v >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_decision_rate", Value: r.v, Labels: []string{r.name}})
		}
	}
	return out, nil
}
