package api

// Agent leaderboard (DESIGN.md §9, PLAN.md WS4):
//
//	GET /api/v1/agents?window=7d&at=
//
// Per agent over the window: turns and outcome rates, p50/p95 queue, start,
// TTFT and duration, tools per turn, cost per successful turn, claim
// accuracy, and (with the Ligus exporter) proposals approved, rejected and
// revised. Read-only.

import (
	"context"
	"net/http"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/ligus"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// AgentRow is one leaderboard row.
type AgentRow struct {
	Agent    string         `json:"agent"` // display key: "name (runtime)", or the runtime
	Name     string         `json:"name"`  // agent name as reported ("" = unnamed)
	Runtimes []string       `json:"runtimes"`
	Turns    int            `json:"turns"`
	Open     int            `json:"open"`
	Outcomes map[string]int `json:"outcomes"` // finished turns by outcome ("unknown" = not classified)
	// SuccessRate and FailureRate are over finished, classified turns; -1
	// when there are none.
	SuccessRate  float64   `json:"success_rate"`
	FailureRate  float64   `json:"failure_rate"`
	Queue        Quantiles `json:"queue_ms"`
	Start        Quantiles `json:"start_ms"`
	TTFT         Quantiles `json:"ttft_ms"`
	Duration     Quantiles `json:"duration_ms"`
	ToolsPerTurn float64   `json:"tools_per_turn"`
	CostUSD      float64   `json:"cost_usd"`
	// CostPerSuccessUSD is CostUSD / successful turns; 0 with no successes.
	CostPerSuccessUSD float64           `json:"cost_per_success_usd"`
	ClaimAccuracy     *claims.Accuracy  `json:"claim_accuracy,omitempty"`
	Proposals         *ProposalStatsRow `json:"proposals,omitempty"`
}

// ProposalStatsRow is ligus.ProposalStats with the agent's display name.
type ProposalStatsRow struct {
	ligus.ProposalStats
	AgentName string `json:"agent_name"`
}

// Leaderboard is the /agents response.
type Leaderboard struct {
	From   time.Time  `json:"from"`
	To     time.Time  `json:"to"`
	Agents []AgentRow `json:"agents"`
	// CostSource says where CostUSD comes from: "ledger" (the cost engine's
	// spend: metered + compute + amortised subscription) or
	// "runtime_estimate" (what the runtimes reported; no cost engine).
	CostSource string `json:"cost_source"`
	// Proposals has every producing agent's proposal stats, including ones
	// with no turns in the window; AgentID "*" is the total.
	Proposals []ProposalStatsRow `json:"proposals"`
}

// BuildLeaderboard is pure. cost maps agent → spend when costSource is
// "ledger"; otherwise turn usage is summed.
func BuildLeaderboard(turns []model.Turn, cost map[string]float64, costSource string, acc []claims.Accuracy,
	props []ProposalStatsRow) []AgentRow {
	type agentAcc struct {
		row                         *AgentRow
		rts                         map[string]bool
		q, st, tt, du               []float64
		tools, finished, successful int
	}
	by := map[string]*agentAcc{}
	for _, t := range turns {
		k := agentKey(t)
		a := by[k]
		if a == nil {
			a = &agentAcc{row: &AgentRow{Agent: k, Name: t.AgentName, Outcomes: map[string]int{}}, rts: map[string]bool{}}
			by[k] = a
		}
		a.rts[t.Runtime] = true
		a.row.Turns++
		a.tools += t.ToolCalls
		if costSource != "ledger" {
			a.row.CostUSD += t.Usage.CostUSD
		}
		if t.Open {
			a.row.Open++
			continue
		}
		o := string(t.Outcome)
		if o == "" {
			o = "unknown"
		} else {
			a.finished++
			if t.Outcome == model.OutcomeSuccess {
				a.successful++
			}
		}
		a.row.Outcomes[o]++
		for _, p := range []struct {
			v   *int64
			dst *[]float64
		}{{t.QueueMS, &a.q}, {t.StartMS, &a.st}, {t.TTFTMS, &a.tt}, {t.DurationMS, &a.du}} {
			if p.v != nil {
				*p.dst = append(*p.dst, float64(*p.v))
			}
		}
	}
	accBy := map[string]claims.Accuracy{}
	for _, a := range acc {
		accBy[a.Agent] = a
	}
	propBy := map[string]ProposalStatsRow{}
	for _, p := range props {
		if p.AgentID != "*" && p.AgentName != "" {
			propBy[p.AgentName] = p
		}
	}
	out := make([]AgentRow, 0, len(by))
	for k, a := range by {
		r := a.row
		for rt := range a.rts {
			r.Runtimes = append(r.Runtimes, rt)
		}
		sort.Strings(r.Runtimes)
		r.SuccessRate, r.FailureRate = -1, -1
		if a.finished > 0 {
			r.SuccessRate = float64(a.successful) / float64(a.finished)
			r.FailureRate = 1 - r.SuccessRate
		}
		r.Queue, r.Start, r.TTFT, r.Duration = quantiles(a.q), quantiles(a.st), quantiles(a.tt), quantiles(a.du)
		if r.Turns > 0 {
			r.ToolsPerTurn = float64(a.tools) / float64(r.Turns)
		}
		if costSource == "ledger" {
			r.CostUSD = cost[k]
		}
		if a.successful > 0 {
			r.CostPerSuccessUSD = r.CostUSD / float64(a.successful)
		}
		// Claims and proposals carry the agent name only.
		if ca, ok := accBy[r.Name]; ok && r.Name != "" {
			r.ClaimAccuracy = &ca
		}
		if p, ok := propBy[r.Name]; ok && r.Name != "" {
			r.Proposals = &p
		}
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Turns != out[j].Turns {
			return out[i].Turns > out[j].Turns
		}
		return out[i].Agent < out[j].Agent
	})
	return out
}

func (s *Server) leaderboard(w http.ResponseWriter, r *http.Request) {
	now, err := asOf(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	window, err := windowParam(r, 7*24*time.Hour)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	lb, err := s.buildLeaderboard(r.Context(), now.Add(-window), now)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, lb)
}

func (s *Server) buildLeaderboard(ctx context.Context, from, to time.Time) (Leaderboard, error) {
	lb := Leaderboard{From: from, To: to, CostSource: "runtime_estimate", Proposals: []ProposalStatsRow{}}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: from, Until: to, Limit: 10000})
	if err != nil {
		return lb, err
	}
	var cost map[string]float64
	if s.Cost != nil {
		if cs, ok := s.Cost.Store.(store.Cost); ok {
			rep, err := ledger.BuildReport(ctx, s.Cost.Store, cs, s.Cost.Config, ledger.Query{GroupBy: []string{ledger.ByAgent, ledger.ByRuntime}, From: from, To: to})
			if err != nil {
				return lb, err
			}
			lb.CostSource = "ledger"
			cost = map[string]float64{}
			for _, g := range rep.Groups {
				cost[agentLabel(g.Key[ledger.ByAgent], g.Key[ledger.ByRuntime])] += g.SpendUSD
			}
		}
	}
	var acc []claims.Accuracy
	if cs, ok := s.Store.(store.CalibrationStore); ok {
		cl, err := cs.Claims(ctx, store.ClaimFilter{Since: from})
		if err != nil {
			return lb, err
		}
		acc = claims.AccuracyByAgent(cl)
	}
	if ls, ok := s.Store.(store.LigusStore); ok {
		ps, err := ls.LigusProposals(ctx, store.LigusFilter{Since: from})
		if err != nil {
			return lb, err
		}
		agents, err := ls.LigusAgents(ctx, "")
		if err != nil {
			return lb, err
		}
		names := map[string]string{}
		for _, a := range agents {
			names[a.ID] = a.Name
		}
		for _, st := range ligus.SummarizeProposals(ps) {
			row := ProposalStatsRow{ProposalStats: st, AgentName: names[st.AgentID]}
			switch {
			case st.AgentID == "*":
				row.AgentName = "all agents"
			case row.AgentName == "" && st.AgentID == "":
				row.AgentName = "primary runtime"
			case row.AgentName == "":
				row.AgentName = st.AgentID
			}
			if st.Proposals > 0 {
				lb.Proposals = append(lb.Proposals, row)
			}
		}
	}
	lb.Agents = BuildLeaderboard(turns, cost, lb.CostSource, acc, lb.Proposals)
	return lb, nil
}
