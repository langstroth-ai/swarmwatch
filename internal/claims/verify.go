package claims

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Policy tunes verification.
type Policy struct {
	// Grace is how long after a claim its evidence may still arrive (sync
	// lag, CI runtime). Before it has passed, missing evidence leaves a
	// target unverifiable rather than contradicted. Default 15 min.
	Grace time.Duration
}

func (p Policy) grace() time.Duration {
	if p.Grace <= 0 {
		return 15 * time.Minute
	}
	return p.Grace
}

// Verify checks one claim against the facts the log shows. covered says
// which fact kinds have a source at all: without one, a claim is
// unverifiable, never contradicted. It is pure.
func Verify(c store.Claim, facts []store.Fact, covered map[string]bool, now time.Time, p Policy) store.Claim {
	deadline := c.Time.Add(p.grace())
	settled := !now.Before(deadline)
	latest := map[string]store.Fact{} // kind|subject -> latest fact up to the deadline
	for _, f := range facts {
		if f.Time.After(deadline) && f.Kind == store.FactProposal {
			continue // a decision after the grace was not the one claimed
		}
		k := f.Kind + "|" + f.Subject
		if cur, ok := latest[k]; !ok || !f.Time.Before(cur.Time) {
			latest[k] = f
		}
	}
	var factKind string
	var ok func(status string) bool
	switch c.Kind {
	case KindClosedProposals:
		factKind, ok = store.FactProposal, func(s string) bool { return s == "approved" || s == "rejected" || s == "applied" }
	case KindApprovedProposals:
		factKind, ok = store.FactProposal, func(s string) bool { return s == "approved" || s == "applied" }
	case KindRejectedProposals:
		factKind, ok = store.FactProposal, func(s string) bool { return s == "rejected" }
	case KindAppliedProposals:
		factKind, ok = store.FactProposal, func(s string) bool { return s == "applied" }
	case KindTestsPass:
		factKind, ok = store.FactCI, func(s string) bool { return s == "pass" }
	case KindCommitted:
		factKind, ok = store.FactCommit, func(string) bool { return true }
	}
	targets := c.Targets
	if len(targets) == 0 && c.Kind == KindTestsPass {
		targets = []string{c.SubjectID} // "tests pass" about the turn itself
	}
	c.Results = c.Results[:0:0]
	for _, t := range targets {
		r := store.TargetResult{Target: t}
		f, seen := latest[factKind+"|"+t]
		switch {
		case factKind == "":
			r.State, r.Reason = store.ClaimUnverifiable, "no source verifies "+c.Kind+" claims"
		case !covered[factKind]:
			r.State, r.Reason = store.ClaimUnverifiable, "no "+factKind+" source is connected"
		case seen && ok(f.Status):
			r.State, r.Reason = store.ClaimVerified, fmt.Sprintf("%s %s %s at %s", factKind, t, f.Status, f.Time.Format(time.RFC3339))
		case seen:
			r.State, r.Reason = store.ClaimContradicted, fmt.Sprintf("%s %s is %s", factKind, t, f.Status)
		case c.Kind == KindTestsPass:
			// CI may simply not have run: absence is not a contradiction.
			r.State, r.Reason = store.ClaimUnverifiable, "no CI result for "+t
		case !settled:
			r.State, r.Reason = store.ClaimUnverifiable, "waiting for evidence until "+deadline.Format(time.RFC3339)
		default:
			r.State, r.Reason = store.ClaimContradicted, fmt.Sprintf("the log has no %s event for %s", factKind, t)
		}
		c.Results = append(c.Results, r)
	}
	c.State = overall(c.Results)
	c.CheckedAt = now
	return c
}

func overall(rs []store.TargetResult) string {
	if len(rs) == 0 {
		return store.ClaimUnverifiable
	}
	all := true
	for _, r := range rs {
		if r.State == store.ClaimContradicted {
			return store.ClaimContradicted
		}
		all = all && r.State == store.ClaimVerified
	}
	if all {
		return store.ClaimVerified
	}
	return store.ClaimUnverifiable
}

// Accuracy is an agent's claim record, counted per target.
type Accuracy struct {
	Agent        string  `json:"agent"`
	Verified     int     `json:"verified"`
	Contradicted int     `json:"contradicted"`
	Unverifiable int     `json:"unverifiable"`
	Rate         float64 `json:"accuracy"` // verified / (verified + contradicted); -1 when neither
}

// AccuracyByAgent summarises verified claims per agent, sorted by agent.
func AccuracyByAgent(cs []store.Claim) []Accuracy {
	by := map[string]*Accuracy{}
	for _, c := range cs {
		a := by[c.Agent]
		if a == nil {
			a = &Accuracy{Agent: c.Agent}
			by[c.Agent] = a
		}
		if len(c.Results) == 0 {
			a.Unverifiable++
		}
		for _, r := range c.Results {
			switch r.State {
			case store.ClaimVerified:
				a.Verified++
			case store.ClaimContradicted:
				a.Contradicted++
			default:
				a.Unverifiable++
			}
		}
	}
	out := make([]Accuracy, 0, len(by))
	for _, a := range by {
		a.Rate = -1
		if d := a.Verified + a.Contradicted; d > 0 {
			a.Rate = float64(a.Verified) / float64(d)
		}
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Agent < out[j].Agent })
	return out
}

// Signal is an alert condition for the alert engine (PLAN.md WS6 rule
// "claim-contradicted" / "claim-accuracy").
type Signal struct {
	Rule    string            `json:"rule"`
	Labels  map[string]string `json:"labels"`
	Value   float64           `json:"value"`
	Summary string            `json:"summary"`
}

// AlertPolicy sets when claims alert.
type AlertPolicy struct {
	MinAccuracy float64 // default 0.8
	MinChecked  int     // verified + contradicted needed before the accuracy alert (default 1)
}

// Alerts returns one signal per contradicted claim and one per agent whose
// claim accuracy is below the minimum.
func Alerts(cs []store.Claim, p AlertPolicy) []Signal {
	if p.MinAccuracy <= 0 {
		p.MinAccuracy = 0.8
	}
	if p.MinChecked <= 0 {
		p.MinChecked = 1
	}
	var out []Signal
	for _, c := range cs {
		if c.State != store.ClaimContradicted {
			continue
		}
		var bad []string
		for _, r := range c.Results {
			if r.State == store.ClaimContradicted {
				bad = append(bad, r.Target)
			}
		}
		out = append(out, Signal{Rule: "claim-contradicted", Labels: map[string]string{"agent": c.Agent, "claim_id": c.ID, "kind": c.Kind},
			Value: float64(len(bad)), Summary: fmt.Sprintf("%s claimed %s %v; the log contradicts %v", c.Agent, c.Kind, c.Targets, bad)})
	}
	for _, a := range AccuracyByAgent(cs) {
		if a.Verified+a.Contradicted >= p.MinChecked && a.Rate >= 0 && a.Rate < p.MinAccuracy {
			out = append(out, Signal{Rule: "claim-accuracy", Labels: map[string]string{"agent": a.Agent}, Value: a.Rate,
				Summary: fmt.Sprintf("%s claim accuracy %.0f%% (%d verified, %d contradicted) below %.0f%%", a.Agent, 100*a.Rate,
					a.Verified, a.Contradicted, 100*p.MinAccuracy)})
		}
	}
	return out
}

// Verifier re-checks claims that are not settled yet against the store.
type Verifier struct {
	Store  store.CalibrationStore
	Policy Policy
	// Lookback bounds which claims are re-checked (default 7 days).
	Lookback time.Duration
}

// Check verifies unverifiable claims from the lookback window and saves the
// verdicts. It returns the claims it changed.
func (v Verifier) Check(ctx context.Context, now time.Time) ([]store.Claim, error) {
	lb := v.Lookback
	if lb <= 0 {
		lb = 7 * 24 * time.Hour
	}
	since := now.Add(-lb)
	cs, err := v.Store.Claims(ctx, store.ClaimFilter{State: store.ClaimUnverifiable, Since: since})
	if err != nil || len(cs) == 0 {
		return nil, err
	}
	facts, covered, err := v.Store.Facts(ctx, since)
	if err != nil {
		return nil, err
	}
	var changed []store.Claim
	for _, c := range cs {
		nc := Verify(c, facts, covered, now, v.Policy)
		if nc.State != c.State || len(nc.Results) != len(c.Results) {
			changed = append(changed, nc)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	return changed, v.Store.SetClaimVerdicts(ctx, changed)
}

// Record stores captured reports: self-reports and claims as rows (claims
// start unverifiable). Callers write Events(rs) through the ingest pipeline
// so the attributes sit next to the turn too.
func Record(ctx context.Context, st store.CalibrationStore, rs []Report) error {
	var srs []store.SelfReport
	var cls []store.Claim
	for _, r := range rs {
		if r.Self != nil {
			srs = append(srs, *r.Self)
		}
		cls = append(cls, r.Claims...)
	}
	if len(srs) > 0 {
		if err := st.AppendSelfReports(ctx, srs); err != nil {
			return err
		}
	}
	if len(cls) > 0 {
		return st.AppendClaims(ctx, cls)
	}
	return nil
}
