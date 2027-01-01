package colony

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Queenright and dilution (bee-inspired-design §9). A colony notices its
// queen is gone because her pheromone stops arriving; a coordinator's
// authority is a refreshed lease, and its absence is the signal. As the
// colony grows the broadcast reaches fewer members in time (dilution), an
// early "colony too big" sign.
//
// With the coordinator contract (docs/spike/colony-contracts.md) each scope
// (a workspace, a workflow run) reports heartbeats with a lease and members
// report receiving them. Without it (Ligus before 2.1) swarmwatch falls back
// to activity: a workspace is "active" when a turn completed within
// Queenright.ActiveWithin, a running workflow when it changed within it.

// Coordinator contract.
const (
	EventCoordHeartbeat = "swarmwatch.coordinator.heartbeat"
	EventCoordReceived  = "swarmwatch.coordinator.received"
	AttrCoordScope      = "swarmwatch.coordinator.scope"    // workspace | workflow_run
	AttrCoordScopeID    = "swarmwatch.coordinator.scope_id" // workspace or workflow run id
	AttrCoordHolder     = "swarmwatch.coordinator.holder"   // host or device holding the lease
	AttrCoordLeaseMS    = "swarmwatch.coordinator.lease_ms"
	AttrCoordEpoch      = "swarmwatch.coordinator.epoch"
	AttrCoordBeat       = "swarmwatch.coordinator.beat"   // heartbeat sequence number
	AttrCoordMember     = "swarmwatch.coordinator.member" // received: the agent or host that got the beat
)

// Queenright statuses.
const (
	QueenRight   = "queenright" // lease fresh
	QueenLapsed  = "lapsed"     // last heartbeat older than its lease
	QueenActive  = "active"     // fallback: recent activity, no lease reported
	QueenQuiet   = "quiet"      // fallback: no recent activity
	EvidenceBeat = "heartbeat"
	EvidenceAct  = "activity"
)

// Beat is one heartbeat with who received it.
type Beat struct {
	Scope, ScopeID, Holder string
	Seq                    string
	Epoch                  string
	Time                   time.Time
	Lease                  time.Duration
	// Received maps member → first receipt time.
	Received map[string]time.Time
}

// Coordinator is one scope's queenright state.
type Coordinator struct {
	Scope    string    `json:"scope"`
	ScopeID  string    `json:"scope_id"`
	Status   string    `json:"status"`
	Evidence string    `json:"evidence"` // heartbeat | activity
	Holder   string    `json:"holder,omitempty"`
	LastSeen time.Time `json:"last_seen,omitzero"`
	AgeMS    int64     `json:"age_ms"`
	LeaseMS  int64     `json:"lease_ms,omitempty"`
	// Holders is the distinct lease holders that sent heartbeats within the
	// last lease; more than one at the same epoch is a split brain
	// ("laying workers", §14).
	Holders    []string `json:"holders,omitempty"`
	SplitBrain bool     `json:"split_brain,omitempty"`
	// Reach is the share of known members that received the last beat
	// within the lease (the dilution metric); -1 when no member reports.
	Reach   float64 `json:"reach"`
	Members int     `json:"members"`
	// ReachTrend is the reach of every complete beat in the window, oldest
	// first, for the "falling as the workspace grows" read.
	ReachTrend []float64 `json:"reach_trend,omitempty"`
}

// Coordinators computes queenright state per scope from heartbeats. A beat
// counts as reaching a member when the member's receipt came within the
// beat's lease. Members are every member that received any beat of the
// scope in the input. Pure.
func Coordinators(beats []Beat, now time.Time) []Coordinator {
	by := map[[2]string][]Beat{}
	for _, b := range beats {
		k := [2]string{b.Scope, b.ScopeID}
		by[k] = append(by[k], b)
	}
	var out []Coordinator
	for k, bs := range by {
		sort.SliceStable(bs, func(i, j int) bool { return bs[i].Time.Before(bs[j].Time) })
		last := bs[len(bs)-1]
		c := Coordinator{Scope: k[0], ScopeID: k[1], Evidence: EvidenceBeat, Holder: last.Holder, LastSeen: last.Time,
			AgeMS: max(now.Sub(last.Time).Milliseconds(), 0), LeaseMS: last.Lease.Milliseconds(), Reach: -1}
		c.Status = QueenRight
		if last.Lease > 0 && now.Sub(last.Time) > last.Lease {
			c.Status = QueenLapsed
		}
		holders := map[string]bool{}
		epochs := map[string]map[string]bool{}
		members := map[string]bool{}
		for _, b := range bs {
			for m := range b.Received {
				members[m] = true
			}
			if last.Lease > 0 && last.Time.Sub(b.Time) <= last.Lease && b.Holder != "" {
				holders[b.Holder] = true
				if epochs[b.Epoch] == nil {
					epochs[b.Epoch] = map[string]bool{}
				}
				epochs[b.Epoch][b.Holder] = true
			}
		}
		c.Holders = sortedKeys(holders)
		for _, hs := range epochs {
			c.SplitBrain = c.SplitBrain || len(hs) > 1
		}
		c.Members = len(members)
		reach := func(b Beat) float64 {
			n := 0
			for _, t := range b.Received {
				if b.Lease <= 0 || t.Sub(b.Time) <= b.Lease {
					n++
				}
			}
			return float64(n) / float64(len(members))
		}
		if len(members) > 0 {
			for _, b := range bs {
				// A beat is complete once its lease has passed (or it is the
				// last one when no lease is reported).
				if b.Lease > 0 && now.Sub(b.Time) < b.Lease && b.Time.Equal(last.Time) {
					continue
				}
				c.ReachTrend = append(c.ReachTrend, reach(b))
			}
			c.Reach = reach(last)
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		return out[i].ScopeID < out[j].ScopeID
	})
	return out
}

// BeatsFromEvents folds heartbeat and receipt events into beats. Pure.
func BeatsFromEvents(evs []store.ColonyEvent) []Beat {
	type key struct{ scope, id, seq string }
	idx := map[key]int{}
	var beats []Beat
	var receipts []store.ColonyEvent
	for _, e := range evs {
		a := e.Attributes
		switch e.Name {
		case EventCoordHeartbeat:
			if a[AttrCoordScopeID] == "" {
				continue
			}
			ms, _ := strconv.ParseInt(a[AttrCoordLeaseMS], 10, 64)
			b := Beat{Scope: firstNonEmpty(a[AttrCoordScope], "workspace"), ScopeID: a[AttrCoordScopeID], Holder: a[AttrCoordHolder],
				Seq: a[AttrCoordBeat], Epoch: a[AttrCoordEpoch], Time: e.Time, Lease: time.Duration(ms) * time.Millisecond,
				Received: map[string]time.Time{}}
			idx[key{b.Scope, b.ScopeID, b.Seq}] = len(beats)
			beats = append(beats, b)
		case EventCoordReceived:
			receipts = append(receipts, e)
		}
	}
	for _, e := range receipts {
		a := e.Attributes
		i, ok := idx[key{firstNonEmpty(a[AttrCoordScope], "workspace"), a[AttrCoordScopeID], a[AttrCoordBeat]}]
		m := a[AttrCoordMember]
		if !ok || m == "" {
			continue
		}
		if t, seen := beats[i].Received[m]; !seen || e.Time.Before(t) {
			beats[i].Received[m] = e.Time
		}
	}
	return beats
}

// QueenrightReport is the queenright view.
type QueenrightReport struct {
	Now          time.Time     `json:"now"`
	Coordinators []Coordinator `json:"coordinators"`
}

// Queenright computes coordinator state: from heartbeats where scopes
// report them, else from activity.
func (s *Service) Queenright(ctx context.Context, now time.Time, window time.Duration) (QueenrightReport, error) {
	c := s.cfg().Queenright
	if window <= 0 {
		window = c.Window.Duration
	}
	rep := QueenrightReport{Now: now, Coordinators: []Coordinator{}}
	evs, err := s.Store.EventsByName(ctx, []string{EventCoordHeartbeat, EventCoordReceived}, now.Add(-window), now.Add(time.Nanosecond), 0)
	if err != nil {
		return rep, err
	}
	rep.Coordinators = Coordinators(BeatsFromEvents(evs), now)
	have := map[[2]string]bool{}
	for _, co := range rep.Coordinators {
		have[[2]string{co.Scope, co.ScopeID}] = true
	}
	// Fallback by activity for scopes without heartbeats.
	turns, err := s.Store.LigusTurns(ctx, store.LigusFilter{Since: now.Add(-window)})
	if err != nil {
		return rep, err
	}
	lastTurn := map[string]time.Time{}
	for _, t := range turns {
		if t.Outcome == model.OutcomeUnknown || t.CompletedAt.IsZero() {
			continue
		}
		if t.CompletedAt.After(lastTurn[t.WorkspaceID]) {
			lastTurn[t.WorkspaceID] = t.CompletedAt
		}
	}
	add := func(scope, id string, last time.Time) {
		if have[[2]string{scope, id}] {
			return
		}
		co := Coordinator{Scope: scope, ScopeID: id, Evidence: EvidenceAct, LastSeen: last, Reach: -1, Status: QueenQuiet}
		if !last.IsZero() {
			co.AgeMS = max(now.Sub(last).Milliseconds(), 0)
			if now.Sub(last) <= c.ActiveWithin.Duration {
				co.Status = QueenActive
			}
		}
		rep.Coordinators = append(rep.Coordinators, co)
	}
	for _, ws := range sortedKeys(lastTurn) {
		add("workspace", ws, lastTurn[ws])
	}
	wfs, err := s.Store.LigusWorkflowRuns(ctx, store.LigusFilter{Since: now.Add(-window)})
	if err != nil {
		return rep, err
	}
	for _, w := range wfs {
		if w.Status == "running" || w.Status == "awaitingGate" {
			add("workflow_run", w.ID, w.UpdatedAt)
		}
	}
	return rep, nil
}

// Queenright checks (alert.ColonyParams.Check).
const (
	CheckLease      = "lease"
	CheckReach      = "reach"
	CheckSplitBrain = "split_brain"
)

func (s *Service) observeQueenright(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.Queenright(ctx, now, r.Window.Duration)
	if err != nil {
		return nil, err
	}
	var out []alert.Observation
	for _, c := range rep.Coordinators {
		if c.Evidence != EvidenceBeat {
			continue // only reported leases can lapse
		}
		l := map[string]string{"scope": c.Scope, "scope_id": c.ScopeID}
		switch r.Check {
		case CheckLease:
			out = append(out, alert.Observation{Labels: l, Value: float64(c.AgeMS) / 1000, Active: c.Status == QueenLapsed,
				Summary: fmt.Sprintf("%s %s has no coordinator: last heartbeat from %s %s ago (lease %s)", c.Scope, c.ScopeID,
					orDash(c.Holder), time.Duration(c.AgeMS)*time.Millisecond, time.Duration(c.LeaseMS)*time.Millisecond)})
		case CheckReach:
			if c.Reach < 0 {
				continue
			}
			out = append(out, alert.Observation{Labels: l, Value: c.Reach, Active: c.Reach < r.Threshold,
				Summary: fmt.Sprintf("%s %s coordinator's last broadcast reached %.0f%% of %d members within its lease (below %.0f%%): the colony may be too big for one coordinator",
					c.Scope, c.ScopeID, 100*c.Reach, c.Members, 100*r.Threshold)})
		case CheckSplitBrain:
			out = append(out, alert.Observation{Labels: l, Value: float64(len(c.Holders)), Active: c.SplitBrain,
				Summary: fmt.Sprintf("%s %s: %d holders heartbeating the same lease epoch (%v): split brain", c.Scope, c.ScopeID,
					len(c.Holders), c.Holders)})
		}
	}
	return out, nil
}

func (s *Service) queenrightSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Queenright(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, c := range rep.Coordinators {
		l := []string{c.Scope, c.ScopeID}
		ok := 0.0
		if c.Status == QueenRight || c.Status == QueenActive {
			ok = 1
		}
		out = append(out, metrics.Sample{Name: "swarmwatch_coordinator_queenright", Value: ok, Labels: append(l, c.Evidence)})
		if !c.LastSeen.IsZero() {
			out = append(out, metrics.Sample{Name: "swarmwatch_coordinator_heartbeat_age_seconds", Value: float64(c.AgeMS) / 1000, Labels: l})
		}
		if c.LeaseMS > 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_coordinator_lease_seconds", Value: float64(c.LeaseMS) / 1000, Labels: l})
		}
		if c.Reach >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_coordinator_broadcast_reach_ratio", Value: c.Reach, Labels: l})
		}
		if c.Evidence == EvidenceBeat {
			out = append(out, metrics.Sample{Name: "swarmwatch_coordinator_holders", Value: float64(len(c.Holders)), Labels: l})
		}
	}
	return out, nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
