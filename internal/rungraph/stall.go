package rungraph

import (
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// StallPolicy holds the thresholds of the stall evaluator (DESIGN.md §5.2).
type StallPolicy struct {
	// StallAfter: an open run with no progress for this long, and no active
	// child, is stalled.
	StallAfter time.Duration
	// AbandonAfter: an open turn with no progress for this long is
	// abandoned; so is a stalled run whose reason is unknown.
	AbandonAfter time.Duration
	// TurnTimeout: an open turn running longer than this times out (0 = off).
	TurnTimeout time.Duration
	// HostTimeout: a host whose last heartbeat is older than this is offline
	// (0 = only an explicit offline event counts).
	HostTimeout time.Duration
}

// DefaultStallPolicy returns the phase-1 defaults.
func DefaultStallPolicy() StallPolicy {
	return StallPolicy{StallAfter: 5 * time.Minute, AbandonAfter: 30 * time.Minute, HostTimeout: 90 * time.Second}
}

// EndpointLoad is the latest queue state of an inference endpoint.
type EndpointLoad struct {
	Endpoint string
	Deferred float64 // requests waiting (llama.cpp requests_deferred, vLLM num_requests_waiting)
	At       time.Time
}

// Snapshot is what the evaluator looks at: open work and the liveness of
// what it runs on.
type Snapshot struct {
	Now       time.Time
	Runs      []model.RunState // runs with status open, stalled or abandoned
	Turns     []model.Turn     // open turns
	Hosts     map[string]model.HostLiveness
	Endpoints map[string]EndpointLoad
}

// Evaluate decides which runs are stalled (and why) and which open turns
// are abandoned or timed out. It is pure and runs on a ticker, so a stall
// appears even when no new data arrives.
func Evaluate(p StallPolicy, s Snapshot) []model.Stall {
	var out []model.Stall
	offline := func(host string) (bool, time.Time) {
		if host == "" {
			return false, time.Time{}
		}
		h, ok := s.Hosts[host]
		if !ok {
			return false, time.Time{}
		}
		if !h.OfflineAt.IsZero() && !h.OfflineAt.Before(h.LastSeen) {
			return true, h.OfflineAt
		}
		if p.HostTimeout > 0 && !h.LastSeen.IsZero() && s.Now.Sub(h.LastSeen) > p.HostTimeout {
			return true, h.LastSeen.Add(p.HostTimeout)
		}
		return false, time.Time{}
	}
	queued := func(ep string) bool {
		l, ok := s.Endpoints[ep]
		return ok && ep != "" && l.Deferred > 0
	}

	runs := map[string]*model.RunState{}
	for i := range s.Runs {
		runs[s.Runs[i].RunID] = &s.Runs[i]
	}

	// Turns.
	hostDown := map[string]string{} // run id -> host that went down under an open turn
	for _, t := range s.Turns {
		if !t.Open {
			continue
		}
		host := t.HostID
		if host == "" && runs[t.RunID] != nil {
			host = runs[t.RunID].HostID
		}
		since := firstNonZero(t.LastProgress, t.Start)
		st := model.Stall{SubjectKind: "turn", SubjectID: t.ID, RunID: t.RunID, Since: since, HostID: host,
			Endpoint: t.Endpoint, EvaluatedAt: s.Now}
		if rs := runs[t.RunID]; rs != nil {
			st.RootID = rs.RootID
		}
		if down, at := offline(host); down && !at.Before(since) {
			st.State, st.Reason, st.Detail = string(model.OutcomeAbandoned), model.StallHostOffline, "host went offline before the turn completed"
			hostDown[t.RunID] = host
			out = append(out, st)
			continue
		}
		switch {
		case p.TurnTimeout > 0 && !t.Start.IsZero() && s.Now.Sub(t.Start) > p.TurnTimeout:
			st.State, st.Reason, st.Detail = string(model.OutcomeTimeout), model.StallUnknown, "open longer than the turn timeout"
			if queued(t.Endpoint) {
				st.Reason = model.StallQueuedOnEndpoint
			}
			out = append(out, st)
		case p.AbandonAfter > 0 && !since.IsZero() && s.Now.Sub(since) > p.AbandonAfter:
			st.State, st.Reason, st.Detail = string(model.OutcomeAbandoned), model.StallUnknown, "no progress past the abandon threshold"
			out = append(out, st)
		}
	}
	openTurnEndpoint := map[string]string{}
	for _, t := range s.Turns {
		if t.Open && t.Endpoint != "" {
			openTurnEndpoint[t.RunID] = t.Endpoint
		}
	}

	// Runs, children first: a parent waiting on a stalled child is stalled
	// for the child's reason.
	children := map[string][]string{}
	for _, r := range s.Runs {
		if r.ParentID != "" && runs[r.ParentID] != nil {
			children[r.ParentID] = append(children[r.ParentID], r.RunID)
		}
	}
	verdict := map[string]*model.Stall{}
	done := map[string]bool{}
	var eval func(id string, depth int) *model.Stall
	eval = func(id string, depth int) *model.Stall {
		if done[id] || depth > 256 {
			return verdict[id]
		}
		done[id] = true
		r := runs[id]
		if r.StageStatus == StagePending {
			// Not started: it waits on its dependencies, which carry the
			// stall if there is one.
			return nil
		}
		idle := s.Now.Sub(r.LastProgress)
		var stalledKid *model.Stall
		active := false
		kids := children[id]
		sort.Strings(kids)
		for _, c := range kids {
			v := eval(c, depth+1)
			switch {
			case v != nil:
				// Prefer a child with a known reason.
				if stalledKid == nil || (stalledKid.Reason == model.StallUnknown && v.Reason != model.StallUnknown) {
					stalledKid = v
				}
			case s.Now.Sub(runs[c].LastProgress) < p.StallAfter:
				active = true
			}
		}
		if active {
			return nil
		}
		st := &model.Stall{SubjectKind: "run", SubjectID: id, RunID: id, RootID: r.RootID, Since: r.LastProgress,
			HostID: r.HostID, Endpoint: firstNonEmpty(r.Endpoint, openTurnEndpoint[id]), GateID: r.GateID,
			State: string(model.RunStalled), EvaluatedAt: s.Now}
		gate := r.StageStatus == StageAwaitingApproval || (r.StageKind == "gate" && !stageDone(r.StageStatus) && r.StageStatus != StagePending && r.StageStatus != "")
		hostOff, _ := offline(r.HostID)
		if h := hostDown[id]; h != "" {
			hostOff, st.HostID = true, h
		}
		q := queued(st.Endpoint)
		switch {
		case hostOff:
			// A dead host stalls its runs at once: nothing will progress.
			st.Reason, st.Detail = model.StallHostOffline, "host "+st.HostID+" is offline"
		case idle < p.StallAfter:
			return nil
		case gate:
			st.Reason, st.Detail = model.StallAwaitingGate, "awaiting approval"
		case q:
			st.Reason, st.Detail = model.StallQueuedOnEndpoint, "endpoint has deferred requests"
		case stalledKid != nil:
			st.Reason, st.Detail = stalledKid.Reason, "waiting on stalled run "+stalledKid.RunID
			st.HostID, st.Endpoint, st.GateID = firstNonEmpty(st.HostID, stalledKid.HostID),
				firstNonEmpty(st.Endpoint, stalledKid.Endpoint), firstNonEmpty(st.GateID, stalledKid.GateID)
		default:
			st.Reason, st.Detail = model.StallUnknown, "no progress"
		}
		if st.Reason == model.StallUnknown && p.AbandonAfter > 0 && idle > p.AbandonAfter {
			st.State, st.Detail = string(model.RunAbandoned), "no progress past the abandon threshold"
		}
		verdict[id] = st
		return st
	}
	ids := make([]string, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		eval(id, 0)
	}
	for _, id := range ids {
		if v := verdict[id]; v != nil {
			out = append(out, *v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SubjectKind != out[j].SubjectKind {
			return out[i].SubjectKind < out[j].SubjectKind
		}
		return out[i].SubjectID < out[j].SubjectID
	})
	return out
}
