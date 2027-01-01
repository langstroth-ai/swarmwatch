package ligus

import (
	"sort"
	"time"
)

// Bounds on the mapper's fold state. The time-based prune (prune) drops
// settled entries older than the retention; these caps bound the state
// whatever the facts hold (a busy workspace, or a facts stream with an
// unbounded number of distinct ids), so the checkpoint and the memory of a
// long-running exporter stay bounded. Over a cap the oldest entries go
// first, settled ones (finished turns, decided proposals, ended workflow
// runs, released leases) before live ones. An evicted entry seen again is
// treated as new; its store row is upserted whole, so nothing is lost but
// the "first seen" events it may emit again.
const (
	maxTurns             = 50_000
	maxPendingMeasures   = 10_000
	maxProposals         = 20_000
	maxWorkflows         = 5_000
	maxStagesPerWorkflow = 512
	maxRosterEntries     = 10_000 // agents, and hosts, across workspaces
	maxWorkspaces        = 1_000  // roster/hosts observation sequence per workspace
	maxLeases            = 10_000
	// capCheckEvery enforces the caps during a read too, so one very large
	// read cannot grow the state without bound before it is checkpointed.
	capCheckEvery = 4096
)

// evictOldest deletes entries of mp, settled ones first and then oldest
// first, until at most limit remain. It returns the deleted keys.
func evictOldest[V any](mp map[string]V, limit int, rank func(V) (settled bool, at time.Time)) []string {
	if len(mp) <= limit {
		return nil
	}
	type ent struct {
		k       string
		settled bool
		at      time.Time
	}
	es := make([]ent, 0, len(mp))
	for k, v := range mp {
		s, at := rank(v)
		es = append(es, ent{k, s, at})
	}
	sort.Slice(es, func(i, j int) bool {
		if es[i].settled != es[j].settled {
			return es[i].settled
		}
		if !es[i].at.Equal(es[j].at) {
			return es[i].at.Before(es[j].at)
		}
		return es[i].k < es[j].k
	})
	n := len(mp) - limit
	out := make([]string, 0, n)
	for _, e := range es[:n] {
		delete(mp, e.k)
		out = append(out, e.k)
	}
	return out
}

// enforceCaps evicts state over the caps.
func (m *Mapper) enforceCaps() {
	evictOldest(m.st.Turns, maxTurns, func(t *turnState) (bool, time.Time) {
		return t.Done, latest(t.LastAct, t.Row.CreatedAt, t.Row.CompletedAt)
	})
	evictOldest(m.st.Pending, maxPendingMeasures, func(p *measure) (bool, time.Time) { return true, p.At })
	evictOldest(m.st.Proposals, maxProposals, func(p *propState) (bool, time.Time) {
		r := p.Row
		return r.Status != ProposalOpen || r.Dismissed || r.SupersededBy != "", latest(r.CreatedAt, r.DecidedAt, r.AppliedAt)
	})
	evictOldest(m.st.Workflows, maxWorkflows, func(w *wfState) (bool, time.Time) {
		return !w.Row.EndedAt.IsZero(), latest(w.Row.StartedAt, w.Row.UpdatedAt, w.Row.EndedAt)
	})
	// Agents and hosts carry their observation seq, not a time: lower seq
	// is older, removed entries go first.
	seqAt := func(q int64) time.Time { return time.Unix(0, q) }
	evictOldest(m.st.Agents, maxRosterEntries, func(a *agentState) (bool, time.Time) { return a.Row.Removed, seqAt(a.Seq) })
	evictOldest(m.st.Hosts, maxRosterEntries, func(h *hostState) (bool, time.Time) { return h.Row.Removed, seqAt(h.Seq) })
	evictOldest(m.st.AgentSeq, maxWorkspaces, func(q int64) (bool, time.Time) { return false, seqAt(q) })
	evictOldest(m.st.HostSeq, maxWorkspaces, func(q int64) (bool, time.Time) { return false, seqAt(q) })
	for _, k := range evictOldest(m.st.Leases, maxLeases, func(l leaseState) (bool, time.Time) { return l.Released, l.At }) {
		delete(m.st.Beats, k)
	}
	// Beats are kept per lease; drop any left without one.
	if len(m.st.Beats) > len(m.st.Leases) {
		for k := range m.st.Beats {
			if _, ok := m.st.Leases[k]; !ok {
				delete(m.st.Beats, k)
			}
		}
	}
}

func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}
