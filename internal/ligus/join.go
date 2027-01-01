package ligus

import (
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Ligus records no tokens or model-call timings, so a Ligus turn is joined to
// the runtime's own OTel session (e.g. Claude Code, from the agent's host)
// by runtime and time window. The join is a guess and is marked inferred;
// it becomes exact once Ligus passes TRACEPARENT / SWARMWATCH_RUN_ID to the
// runtimes it launches (DESIGN.md §6.3 follow-up).

// runtimeOf maps a Ligus runtime id to a swarmwatch runtime name.
func runtimeOf(id string) string {
	switch id {
	case "claude-code", "claude", "claudeCode":
		return model.RuntimeClaudeCode
	case "copilot", "copilot-cli", "copilotCli":
		return model.RuntimeCopilotCLI
	}
	return id
}

// Join confidences: one candidate in the window, or the closest of several.
const (
	JoinConfidenceUnique    = 0.6
	JoinConfidenceAmbiguous = 0.3
)

// JoinTurns pairs finished Ligus turns with root runs of the turn's runtime
// that start within slack of the turn's [created, completed] window, each
// run at most once, closest start first. It is pure.
func JoinTurns(turns []store.LigusTurn, runs []model.Run, slack time.Duration) []store.LigusEdgeHint {
	type cand struct {
		turn int
		run  int
		gap  time.Duration
		n    int
	}
	var cands []cand
	for ti, t := range turns {
		if t.Removed || t.CompletedAt.IsZero() || t.RuntimeID == "" {
			continue
		}
		rt := runtimeOf(t.RuntimeID)
		from := t.CreatedAt
		if !t.ClaimedAt.IsZero() && t.ClaimedAt.Before(from) {
			from = t.ClaimedAt
		}
		lo, hi := from.Add(-slack), t.CompletedAt.Add(slack)
		var mine []cand
		for ri, r := range runs {
			if r.Runtime != rt || r.ParentID != "" || r.Start.Before(lo) || r.Start.After(hi) {
				continue
			}
			gap := r.Start.Sub(from)
			if gap < 0 {
				gap = -gap
			}
			mine = append(mine, cand{turn: ti, run: ri, gap: gap})
		}
		for i := range mine {
			mine[i].n = len(mine)
		}
		cands = append(cands, mine...)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].gap != cands[j].gap {
			return cands[i].gap < cands[j].gap
		}
		if cands[i].turn != cands[j].turn {
			return cands[i].turn < cands[j].turn
		}
		return runs[cands[i].run].ID < runs[cands[j].run].ID
	})
	usedTurn, usedRun := map[int]bool{}, map[int]bool{}
	var out []store.LigusEdgeHint
	for _, c := range cands {
		if usedTurn[c.turn] || usedRun[c.run] {
			continue
		}
		usedTurn[c.turn], usedRun[c.run] = true, true
		t, r := turns[c.turn], runs[c.run]
		conf := JoinConfidenceUnique
		if c.n > 1 {
			conf = JoinConfidenceAmbiguous
		}
		out = append(out, store.LigusEdgeHint{SessionID: t.ChatID, Edge: model.Edge{
			From: t.RunID, To: r.ID, Kind: model.EdgeSpawn, Evidence: model.EvidenceInferred, Confidence: conf,
			Reason: "ligus turn " + t.MessageID + " and " + r.Runtime + " session overlap in time",
		}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].From+out[i].To < out[j].From+out[j].To })
	return out
}
