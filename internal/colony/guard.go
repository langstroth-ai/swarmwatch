package colony

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
)

// Guard view (bee-inspired-design §11). Guard bees trade false accepts
// against false rejects and move the threshold with the risk; security
// tooling usually hides the false-reject side. The guard view shows every
// boundary decision by gate and source, split by whether the subject was a
// nestmate (a real member, device or approved tool) or a stranger, so a
// rising nestmate reject rate (the threshold is too tight) is visible.
//
// Sources report decisions as swarmwatch.guard.decision events, and tool
// selection drops as swarmwatch.tools.selected events
// (docs/spike/colony-contracts.md): a tool dropped by the cap or a name
// collision is a nestmate reject at the mcp_tool gate.

// Guard contract.
const (
	EventGuardDecision  = "swarmwatch.guard.decision"
	EventToolsSelected  = "swarmwatch.tools.selected"
	AttrGuardGate       = "swarmwatch.guard.gate"    // device_join | sync_event | tool_call | mcp_tool | egress
	AttrGuardVerdict    = "swarmwatch.guard.verdict" // accept | reject
	AttrGuardSource     = "swarmwatch.guard.source"  // device id, MCP server, relay
	AttrGuardSubject    = "swarmwatch.guard.subject" // nestmate | stranger | unknown
	AttrGuardReason     = "swarmwatch.guard.reason"  // short code
	AttrToolsServer     = "swarmwatch.tool.server"
	AttrToolsDroppedCap = "swarmwatch.tools.dropped_cap"
	AttrToolsDroppedCol = "swarmwatch.tools.dropped_collision"
	SubjectNestmate     = "nestmate"
	SubjectStranger     = "stranger"
	SubjectUnknown      = "unknown"
)

// GuardDecision is one boundary decision.
type GuardDecision struct {
	Gate, Source, Subject, Reason string
	Reject                        bool
	Time                          time.Time
	Count                         int // decisions this record stands for (tool drops are batched)
}

// GuardRow is one gate × source.
type GuardRow struct {
	Gate            string         `json:"gate"`
	Source          string         `json:"source"`
	Accepts         int            `json:"accepts"`
	Rejects         int            `json:"rejects"`
	NestmateRejects int            `json:"nestmate_rejects"`
	NestmateTotal   int            `json:"nestmate_total"`
	StrangerRejects int            `json:"stranger_rejects"`
	Reasons         map[string]int `json:"reasons,omitempty"`
	// FalseRejectRate is nestmate rejects over nestmate decisions; -1 when
	// no nestmate decision was seen.
	FalseRejectRate float64 `json:"false_reject_rate"`
}

// GuardBucket is the colony's nestmate false-reject rate over one bucket.
type GuardBucket struct {
	Start           time.Time `json:"start"`
	NestmateTotal   int       `json:"nestmate_total"`
	NestmateRejects int       `json:"nestmate_rejects"`
	StrangerRejects int       `json:"stranger_rejects"`
	FalseRejectRate float64   `json:"false_reject_rate"` // -1 when no nestmate decision
}

// GuardSummary aggregates decisions by gate and source, and buckets the
// nestmate false-reject rate over [since, now) by step. Pure.
func GuardSummary(ds []GuardDecision, since, now time.Time, step time.Duration) ([]GuardRow, []GuardBucket) {
	by := map[[2]string]*GuardRow{}
	if step <= 0 {
		step = now.Sub(since)
	}
	nb := max(int((now.Sub(since)+step-1)/step), 1)
	buckets := make([]GuardBucket, nb)
	for i := range buckets {
		buckets[i].Start = since.Add(time.Duration(i) * step)
	}
	for _, d := range ds {
		if d.Time.Before(since) || !d.Time.Before(now) {
			continue
		}
		n := max(d.Count, 1)
		k := [2]string{d.Gate, d.Source}
		r := by[k]
		if r == nil {
			r = &GuardRow{Gate: d.Gate, Source: d.Source, Reasons: map[string]int{}}
			by[k] = r
		}
		b := &buckets[min(int(d.Time.Sub(since)/step), nb-1)]
		if d.Reject {
			r.Rejects += n
			if d.Reason != "" {
				r.Reasons[d.Reason] += n
			}
		} else {
			r.Accepts += n
		}
		switch d.Subject {
		case SubjectNestmate:
			r.NestmateTotal += n
			b.NestmateTotal += n
			if d.Reject {
				r.NestmateRejects += n
				b.NestmateRejects += n
			}
		case SubjectStranger:
			if d.Reject {
				r.StrangerRejects += n
				b.StrangerRejects += n
			}
		}
	}
	rate := func(rej, tot int) float64 {
		if tot == 0 {
			return -1
		}
		return float64(rej) / float64(tot)
	}
	rows := make([]GuardRow, 0, len(by))
	for _, r := range by {
		r.FalseRejectRate = rate(r.NestmateRejects, r.NestmateTotal)
		if len(r.Reasons) == 0 {
			r.Reasons = nil
		}
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Gate != rows[j].Gate {
			return rows[i].Gate < rows[j].Gate
		}
		return rows[i].Source < rows[j].Source
	})
	for i := range buckets {
		buckets[i].FalseRejectRate = rate(buckets[i].NestmateRejects, buckets[i].NestmateTotal)
	}
	return rows, buckets
}

// GuardDecisions reads decisions from guard and tool-selection events.
func guardDecisions(evs []evLike) []GuardDecision {
	var out []GuardDecision
	for _, e := range evs {
		a := e.attrs
		switch e.name {
		case EventGuardDecision:
			sub := a[AttrGuardSubject]
			if sub != SubjectNestmate && sub != SubjectStranger {
				sub = SubjectUnknown
			}
			out = append(out, GuardDecision{Gate: firstNonEmpty(a[AttrGuardGate], "unknown"), Source: a[AttrGuardSource],
				Subject: sub, Reason: a[AttrGuardReason], Reject: a[AttrGuardVerdict] == "reject", Time: e.time, Count: 1})
		case EventToolsSelected:
			for _, k := range []struct{ attr, reason string }{{AttrToolsDroppedCap, "cap"}, {AttrToolsDroppedCol, "name_collision"}} {
				if n, _ := strconv.Atoi(a[k.attr]); n > 0 {
					out = append(out, GuardDecision{Gate: "mcp_tool", Source: a[AttrToolsServer], Subject: SubjectNestmate,
						Reason: k.reason, Reject: true, Time: e.time, Count: n})
				}
			}
		}
	}
	return out
}

type evLike struct {
	name  string
	time  time.Time
	attrs map[string]string
}

// GuardReport is the guard view.
type GuardReport struct {
	Since   time.Time     `json:"since"`
	Now     time.Time     `json:"now"`
	Rows    []GuardRow    `json:"rows"`
	Buckets []GuardBucket `json:"buckets"`
	// FalseRejectRate is the colony's nestmate reject rate over the window
	// (-1 when none was seen).
	FalseRejectRate float64 `json:"false_reject_rate"`
	NestmateTotal   int     `json:"nestmate_total"`
}

// Guard computes the guard view over [now-window, now] with buckets of
// step (0 = Guard.Bucket).
func (s *Service) Guard(ctx context.Context, now time.Time, window, step time.Duration) (GuardReport, error) {
	c := s.cfg().Guard
	if window <= 0 {
		window = c.Window.Duration
	}
	if step <= 0 {
		step = c.Bucket.Duration
	}
	since := now.Add(-window)
	rep := GuardReport{Since: since, Now: now, Rows: []GuardRow{}, Buckets: []GuardBucket{}, FalseRejectRate: -1}
	evs, err := s.Store.EventsByName(ctx, []string{EventGuardDecision, EventToolsSelected}, since, now, 0)
	if err != nil {
		return rep, err
	}
	ls := make([]evLike, 0, len(evs))
	for _, e := range evs {
		ls = append(ls, evLike{e.Name, e.Time, e.Attributes})
	}
	ds := guardDecisions(ls)
	rep.Rows, rep.Buckets = GuardSummary(ds, since, now, step)
	rej := 0
	for _, r := range rep.Rows {
		rep.NestmateTotal += r.NestmateTotal
		rej += r.NestmateRejects
	}
	if rep.NestmateTotal > 0 {
		rep.FalseRejectRate = float64(rej) / float64(rep.NestmateTotal)
	}
	return rep, nil
}

func (s *Service) observeGuard(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.Guard(ctx, now, r.Window.Duration, r.Window.Duration)
	if err != nil {
		return nil, err
	}
	var out []alert.Observation
	for _, row := range rep.Rows {
		if row.NestmateTotal < max(r.MinTurns, 1) {
			continue
		}
		out = append(out, alert.Observation{Labels: map[string]string{"gate": row.Gate, "source": row.Source},
			Value: row.FalseRejectRate, Active: row.FalseRejectRate >= r.Threshold,
			Summary: fmt.Sprintf("guard at %s (%s) refused %d of %d nestmates in %s (%.0f%%): the threshold may be too tight",
				row.Gate, orDash(row.Source), row.NestmateRejects, row.NestmateTotal, r.Window.Duration, 100*row.FalseRejectRate)})
	}
	return out, nil
}

func (s *Service) guardSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Guard(ctx, now, 0, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, r := range rep.Rows {
		l := []string{r.Gate, r.Source}
		out = append(out,
			metrics.Sample{Name: "swarmwatch_guard_rejects", Value: float64(r.Rejects), Labels: append(l, "all")},
			metrics.Sample{Name: "swarmwatch_guard_rejects", Value: float64(r.NestmateRejects), Labels: append(l, SubjectNestmate)},
			metrics.Sample{Name: "swarmwatch_guard_rejects", Value: float64(r.StrangerRejects), Labels: append(l, SubjectStranger)},
			metrics.Sample{Name: "swarmwatch_guard_decisions", Value: float64(r.Accepts + r.Rejects), Labels: l})
		if r.FalseRejectRate >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_guard_false_reject_ratio", Value: r.FalseRejectRate, Labels: l})
		}
	}
	return out, nil
}
