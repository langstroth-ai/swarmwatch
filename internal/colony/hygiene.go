package colony

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Hygiene panel (bee-inspired-design §12). Social immunity: the colony's
// envelope protects individuals, and hygienic bees remove diseased brood
// before it spreads. Per workspace over the window:
//
//	redaction, injection_detected, egress_blocked, secret_in_diff, envelope_tightened
//	                 counted from swarmwatch.hygiene events the workspace's envelope reports (contract)
//	stale_worktrees  swarmwatch.worktree.state events with state stale or abandoned (contract)
//	stale_proposals  Ligus proposals still open past Hygiene.StaleAfter (default 7d): capped dead brood
//	abandoned_turns  turns the stall evaluator marked abandoned in the window
//
// Workspaces come from ligus.workspace_id (or swarmwatch.workspace.id) on
// the events, and from the Ligus rows; "-" when unknown.

// Hygiene contract.
const (
	EventHygiene       = "swarmwatch.hygiene"
	EventWorktreeState = "swarmwatch.worktree.state"
	AttrHygieneKind    = "swarmwatch.hygiene.kind"
	AttrHygieneCount   = "swarmwatch.hygiene.count"
	AttrWorktreeState  = "swarmwatch.worktree.state"
	AttrWorkspaceID    = "swarmwatch.workspace.id"
	attrLigusWorkspace = "ligus.workspace_id"
)

// HygieneRow is one workspace's hygiene counts.
type HygieneRow struct {
	Workspace string         `json:"workspace"`
	Counts    map[string]int `json:"counts"`
}

// Hygiene count keys beyond the reported kinds.
const (
	HygStaleWorktrees = "stale_worktrees"
	HygStaleProposals = "stale_proposals"
	HygAbandonedTurns = "abandoned_turns"
)

// HygieneReport is the hygiene panel.
type HygieneReport struct {
	Since      time.Time    `json:"since"`
	Now        time.Time    `json:"now"`
	StaleAfter string       `json:"stale_after"`
	Rows       []HygieneRow `json:"rows"`
}

// Hygiene computes the panel over [now-window, now].
func (s *Service) Hygiene(ctx context.Context, now time.Time, window time.Duration) (HygieneReport, error) {
	c := s.cfg().Hygiene
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	rep := HygieneReport{Since: since, Now: now, StaleAfter: c.StaleAfter.String(), Rows: []HygieneRow{}}
	by := map[string]map[string]int{}
	add := func(ws, k string, n int) {
		ws = firstNonEmpty(ws, "-")
		if by[ws] == nil {
			by[ws] = map[string]int{}
		}
		by[ws][k] += n
	}
	evs, err := s.Store.EventsByName(ctx, []string{EventHygiene, EventWorktreeState}, since, now, 0)
	if err != nil {
		return rep, err
	}
	for _, e := range evs {
		ws := firstNonEmpty(e.Attributes[AttrWorkspaceID], e.Attributes[attrLigusWorkspace])
		switch e.Name {
		case EventHygiene:
			n := 1
			if v := atoiPos(e.Attributes[AttrHygieneCount]); v > 0 {
				n = v
			}
			add(ws, firstNonEmpty(e.Attributes[AttrHygieneKind], "unknown"), n)
		case EventWorktreeState:
			if st := e.Attributes[AttrWorktreeState]; st == "stale" || st == "abandoned" {
				add(ws, HygStaleWorktrees, 1)
			}
		}
	}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{})
	if err != nil {
		return rep, err
	}
	for _, p := range props {
		if p.Status == "open" && !p.Dismissed && p.SupersededBy == "" && now.Sub(p.CreatedAt) > c.StaleAfter.Duration {
			add(p.WorkspaceID, HygStaleProposals, 1)
		}
	}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Outcome: model.OutcomeAbandoned, Since: since, Until: now, Limit: 10000})
	if err != nil {
		return rep, err
	}
	if len(turns) > 0 {
		lts, err := s.Store.LigusTurns(ctx, store.LigusFilter{Since: since.Add(-24 * time.Hour)})
		if err != nil {
			return rep, err
		}
		wsOf := map[string]string{}
		for _, t := range lts {
			wsOf[t.MessageID] = t.WorkspaceID
		}
		for _, t := range turns {
			add(wsOf[t.ID], HygAbandonedTurns, 1)
		}
	}
	for _, ws := range sortedKeys(by) {
		rep.Rows = append(rep.Rows, HygieneRow{Workspace: ws, Counts: by[ws]})
	}
	return rep, nil
}

func atoiPos(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
		if n > 1_000_000 {
			return 1_000_000
		}
	}
	return n
}

func (s *Service) hygieneSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Hygiene(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, r := range rep.Rows {
		for _, k := range sortedKeys(r.Counts) {
			out = append(out, metrics.Sample{Name: "swarmwatch_hygiene_events", Value: float64(r.Counts[k]), Labels: []string{r.Workspace, k}})
		}
	}
	return out, nil
}
