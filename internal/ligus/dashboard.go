package ligus

import (
	"sort"
	"time"
)

// Dashboard is the subset of Ligus serve's dashboard metrics that the facts
// determine (crates/ligus-cli/src/serve/dashboard_ligus.rs), computed with
// the same definitions where the facts allow. Metrics that depend on live
// presence or on who is asking (agents.online, hosts, proposals.awaiting_me,
// sync.*) are not in the facts and not here. The facts do not say which
// chats are archived, so archived chats count here and not in Ligus serve.
type Dashboard struct {
	AgentsTotal      int            `json:"agents.total"`
	AgentsBusy       int            `json:"agents.busy"`
	ProposalsOpen    int            `json:"proposals.open"`
	WorkflowsRunning int            `json:"workflows.running"`
	WorkflowsAwait   int            `json:"workflows.awaiting_approval"`
	WorkflowsFailed  int            `json:"workflows.failed_today"`
	WorkflowsDone    int            `json:"workflows.completed_today"`
	TurnsToday       int            `json:"turns.today"`
	Turns7d          int            `json:"turns.7d"`
	TurnsByAgent7d   map[string]int `json:"turns.by_agent_7d"`
}

// streamStale is Ligus serve's STREAM_STALE_SECS: an older streaming reply
// is a leftover, not a busy agent.
const streamStale = 600 * time.Second

// Dashboard computes workspace ws's metrics at now; "today" starts at
// midnight in loc (Ligus serve uses the host's UTC offset).
func (m *Mapper) Dashboard(ws string, now time.Time, loc *time.Location) Dashboard {
	if loc == nil {
		loc = time.UTC
	}
	lt := now.In(loc)
	today := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, loc)
	weekAgo := now.Add(-7 * 24 * time.Hour)
	d := Dashboard{TurnsByAgent7d: map[string]int{}}

	roster := map[string]bool{}
	for _, a := range m.st.Agents {
		if a.Row.WorkspaceID == ws && !a.Row.Removed {
			roster[a.Row.ID] = true
		}
	}
	d.AgentsTotal = len(roster)
	busy := map[string]bool{}
	for _, t := range m.st.Turns {
		r := t.Row
		if r.WorkspaceID != ws {
			continue
		}
		if !t.Done && r.Streaming && now.Sub(r.CreatedAt) < streamStale && roster[r.AgentID] {
			busy[r.AgentID] = true
		}
		if !r.CreatedAt.Before(weekAgo) && !r.CreatedAt.After(now) {
			d.Turns7d++
			d.TurnsByAgent7d[r.AgentName]++
		}
		if !r.CreatedAt.Before(today) && !r.CreatedAt.After(now) {
			d.TurnsToday++
		}
	}
	d.AgentsBusy = len(busy)

	for _, ps := range m.st.Proposals {
		if r := ps.Row; r.WorkspaceID == ws && r.Status == ProposalOpen && !r.Dismissed && r.SupersededBy == "" {
			d.ProposalsOpen++
		}
	}
	for _, w := range m.st.Workflows {
		r := w.Row
		if r.WorkspaceID != ws {
			continue
		}
		switch r.Status {
		case "running":
			d.WorkflowsRunning++
		case "awaitingGate":
			d.WorkflowsAwait++
		case "failed":
			if !r.UpdatedAt.Before(today) {
				d.WorkflowsFailed++
			}
		case "completed":
			if !r.UpdatedAt.Before(today) {
				d.WorkflowsDone++
			}
		}
	}
	return d
}

// Workspaces lists the (pseudonymous) workspaces seen, sorted.
func (m *Mapper) Workspaces() []string {
	set := map[string]bool{}
	for _, t := range m.st.Turns {
		set[t.Row.WorkspaceID] = true
	}
	for _, a := range m.st.Agents {
		set[a.Row.WorkspaceID] = true
	}
	for _, p := range m.st.Proposals {
		set[p.Row.WorkspaceID] = true
	}
	for _, w := range m.st.Workflows {
		set[w.Row.WorkspaceID] = true
	}
	delete(set, "")
	out := make([]string, 0, len(set))
	for ws := range set {
		out = append(out, ws)
	}
	sort.Strings(out)
	return out
}
