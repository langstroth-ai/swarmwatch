package ligus

import (
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Stall reasons (DESIGN.md §5.2).
const (
	StallAwaitingGate = "awaiting gate"
)

// Stall is a stage run that has been waiting longer than policy allows.
type Stall struct {
	RunID         string        `json:"run_id"`
	WorkflowRunID string        `json:"workflow_run_id"`
	NodeID        string        `json:"node_id"`
	ProposalID    string        `json:"proposal_id,omitempty"`
	Reason        string        `json:"reason"`
	Since         time.Time     `json:"since"`
	For           time.Duration `json:"for_ns"`
}

// Stalls returns the stages that have been awaiting approval at a gate for
// longer than after, oldest first. It is pure so the run-graph's stall
// ticker (PLAN.md WS2) can call it with rows from store.LigusStageRuns.
func Stalls(stages []store.LigusStageRun, now time.Time, after time.Duration) []Stall {
	var out []Stall
	for _, s := range stages {
		if s.Status != "awaitingApproval" || s.StatusSince.IsZero() {
			continue
		}
		if d := now.Sub(s.StatusSince); d > after {
			out = append(out, Stall{
				RunID: s.RunID, WorkflowRunID: s.WorkflowRunID, NodeID: s.NodeID, ProposalID: s.ProposalID,
				Reason: StallAwaitingGate, Since: s.StatusSince, For: d,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Since.Equal(out[j].Since) {
			return out[i].Since.Before(out[j].Since)
		}
		return out[i].RunID < out[j].RunID
	})
	return out
}
