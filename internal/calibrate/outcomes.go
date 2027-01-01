package calibrate

import (
	"hash/fnv"
	"sort"
	"time"
)

// Outcome signal kinds. Hard signals (measured by the system) come first;
// an LLM judge is used only for fuzzy outcomes and only when nothing harder
// exists (PLAN.md WS7 "hard signals first").
const (
	SignalRevert   = "revert"            // an approved change was reverted
	SignalCI       = "ci"                // CI / test result, or swarmwatch wrap exit status
	SignalDecision = "proposal_decision" // approved or applied = success, rejected = failure
	SignalEdit     = "edit_distance"     // human edits to the applied change, as a share of its lines
	SignalFollowUp = "followup_fix"      // a fix turn on the same proposal or branch soon after
	SignalJudge    = "judge"             // sampled LLM-as-judge grade
	SignalGraded   = "graded"            // offline benchmark grade
)

// tier orders signals: lower is harder.
func tier(kind string) int {
	switch kind {
	case SignalRevert, SignalCI, SignalGraded:
		return 0
	case SignalDecision:
		return 1
	case SignalEdit, SignalFollowUp:
		return 2
	case SignalJudge:
		return 3
	}
	return 4
}

// Signal is one measured outcome of a subject (turn, proposal, claim).
type Signal struct {
	Kind    string    `json:"kind"`
	Success bool      `json:"success"`
	Time    time.Time `json:"time"`
}

// Resolve reduces a subject's signals to one success flag using only the
// hardest tier present; within it any failure wins. ok is false when there
// are no signals.
func Resolve(sigs []Signal) (success bool, kind string, ok bool) {
	best := 99
	for _, s := range sigs {
		best = min(best, tier(s.Kind))
	}
	if best == 99 {
		return false, "", false
	}
	success = true
	for _, s := range sigs {
		if tier(s.Kind) != best {
			continue
		}
		if kind == "" || !s.Success {
			kind = s.Kind
		}
		success = success && s.Success
	}
	return success, kind, true
}

// ProposalHistory is what the log says about one decided proposal.
type ProposalHistory struct {
	ProposalID string
	Status     string // approved | applied | rejected
	DecidedAt  time.Time
	RevertedAt time.Time // zero = never reverted
	Branch     string    // worktree branch the change landed on, if known
}

// TurnRef is a turn from the run graph that may follow up on a proposal.
type TurnRef struct {
	TurnID     string
	RunID      string
	Time       time.Time
	ProposalID string
	Branch     string
}

// ProposalVerdict is a proposal's measured outcome.
type ProposalVerdict struct {
	ProposalID string   `json:"proposal_id"`
	Success    bool     `json:"success"`
	Kind       string   `json:"kind"` // the signal that decided it
	Signals    []Signal `json:"signals"`
	FollowUps  []string `json:"followup_turns,omitempty"` // linked fix turns
}

// JudgeProposal turns a proposal's history into signals: the decision; a
// revert within window of the decision (approved-then-reverted is a
// failure); and fix turns on the same proposal or branch within window,
// which are linked to it (and count only when no harder signal exists).
func JudgeProposal(h ProposalHistory, turns []TurnRef, window time.Duration) ProposalVerdict {
	v := ProposalVerdict{ProposalID: h.ProposalID}
	approved := h.Status == "approved" || h.Status == "applied"
	v.Signals = append(v.Signals, Signal{Kind: SignalDecision, Success: approved, Time: h.DecidedAt})
	end := h.DecidedAt.Add(window)
	if approved && !h.RevertedAt.IsZero() && !h.RevertedAt.Before(h.DecidedAt) && !h.RevertedAt.After(end) {
		v.Signals = append(v.Signals, Signal{Kind: SignalRevert, Success: false, Time: h.RevertedAt})
	}
	for _, t := range turns {
		if t.Time.Before(h.DecidedAt) || t.Time.After(end) {
			continue
		}
		if (t.ProposalID != "" && t.ProposalID == h.ProposalID) || (h.Branch != "" && t.Branch == h.Branch) {
			v.FollowUps = append(v.FollowUps, t.TurnID)
		}
	}
	sort.Strings(v.FollowUps)
	if len(v.FollowUps) > 0 {
		v.Signals = append(v.Signals, Signal{Kind: SignalFollowUp, Success: false, Time: h.DecidedAt})
	}
	v.Success, v.Kind, _ = Resolve(v.Signals)
	return v
}

// EditSignal turns line counts (never content) into a signal: success when
// humans changed at most maxShare of the applied change's lines.
func EditSignal(appliedLines, editedLines int, maxShare float64, at time.Time) Signal {
	share := 1.0
	if appliedLines > 0 {
		share = float64(editedLines) / float64(appliedLines)
	}
	return Signal{Kind: SignalEdit, Success: share <= maxShare, Time: at}
}

// Sample decides deterministically whether a subject is sent to the LLM
// judge, so a fixed rate gives a stable sample across restarts.
func Sample(subjectID string, rate float64) bool {
	if rate <= 0 {
		return false
	}
	if rate >= 1 {
		return true
	}
	h := fnv.New64a()
	h.Write([]byte(subjectID))
	return float64(h.Sum64()%1_000_000)/1_000_000 < rate
}

// JudgedPair is a subject graded by both the judge and a human.
type JudgedPair struct {
	Judge, Human bool
}

// Agreement is how well the judge matches the human-graded subset.
type Agreement struct {
	N         int     `json:"n"`
	Agreement float64 `json:"agreement"`
	Kappa     float64 `json:"kappa"` // Cohen's kappa; 0 = chance, 1 = perfect
}

// JudgeAgreement compares judge and human grades.
func JudgeAgreement(ps []JudgedPair) Agreement {
	a := Agreement{N: len(ps)}
	if len(ps) == 0 {
		return a
	}
	var agree, j1, h1 float64
	for _, p := range ps {
		if p.Judge == p.Human {
			agree++
		}
		j1 += b2f(p.Judge)
		h1 += b2f(p.Human)
	}
	n := float64(len(ps))
	po := agree / n
	pe := (j1/n)*(h1/n) + (1-j1/n)*(1-h1/n)
	a.Agreement = po
	if pe < 1 {
		a.Kappa = (po - pe) / (1 - pe)
	} else {
		a.Kappa = 1
	}
	return a
}
