package ligus

import (
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// ProposalStats are the proposal metrics of DESIGN.md §9's leaderboard and
// acceptance 4: approvals, rejections, revises (request-changes), time to
// decision, approval rate and revise loops.
type ProposalStats struct {
	AgentID     string  `json:"agent_id"` // producing agent; "" = primary runtime or authorless
	Proposals   int     `json:"proposals"`
	Approved    int     `json:"approved"` // approved or applied
	Rejected    int     `json:"rejected"`
	Open        int     `json:"open"` // still open, not dismissed or superseded
	Revises     int     `json:"revises"`
	ReviseLoops int     `json:"revise_loops"` // proposals that are a revised version of another
	Applied     int     `json:"applied"`
	Superseded  int     `json:"superseded"`
	Dismissed   int     `json:"dismissed"`
	Decided     int     `json:"decided"`
	MeanDecide  float64 `json:"mean_time_to_decision_s"`
	// ApprovalRate is approved / (approved + rejected); 0 with no decisions.
	ApprovalRate float64 `json:"approval_rate"`
}

// SummarizeProposals returns stats per producing agent plus a total (AgentID
// "*") first. It is pure.
func SummarizeProposals(ps []store.LigusProposal) []ProposalStats {
	by := map[string]*ProposalStats{}
	total := &ProposalStats{AgentID: "*"}
	var sums = map[*ProposalStats]time.Duration{}
	for _, p := range ps {
		s, ok := by[p.ProducingAgentID]
		if !ok {
			s = &ProposalStats{AgentID: p.ProducingAgentID}
			by[p.ProducingAgentID] = s
		}
		for _, x := range []*ProposalStats{s, total} {
			x.Proposals++
			x.Revises += p.Revises
			if p.Revision > 0 {
				x.ReviseLoops++
			}
			switch p.Status {
			case ProposalApproved, ProposalApplied:
				x.Approved++
				if p.Status == ProposalApplied {
					x.Applied++
				}
			case ProposalRejected:
				x.Rejected++
			case ProposalOpen:
				if !p.Dismissed && p.SupersededBy == "" {
					x.Open++
				}
			}
			if p.SupersededBy != "" {
				x.Superseded++
			}
			if p.Dismissed {
				x.Dismissed++
			}
			if !p.DecidedAt.IsZero() {
				x.Decided++
				sums[x] += p.DecidedAt.Sub(p.CreatedAt)
			}
		}
	}
	out := []ProposalStats{}
	finish := func(x *ProposalStats) {
		if x.Decided > 0 {
			x.MeanDecide = (sums[x] / time.Duration(x.Decided)).Seconds()
		}
		if d := x.Approved + x.Rejected; d > 0 {
			x.ApprovalRate = float64(x.Approved) / float64(d)
		}
		out = append(out, *x)
	}
	finish(total)
	for _, k := range sortedKeys(by) {
		finish(by[k])
	}
	sort.SliceStable(out[1:], func(i, j int) bool { return out[1+i].AgentID < out[1+j].AgentID })
	return out
}
