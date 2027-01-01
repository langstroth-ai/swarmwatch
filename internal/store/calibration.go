package store

import (
	"context"
	"time"
)

// Calibration & claims (PLAN.md WS7). Self-reports and claims come only from
// structured sources (a Ligus message/proposal field, an MCP report tool,
// swarmwatch.claim.* / swarmwatch.self_report.* attributes), never from
// message text.

// Sources of a calibration series. Live and offline are never mixed.
const (
	CalibrationLive    = "live"
	CalibrationOffline = "offline"
)

// SelfReport is what an agent stated about its own work.
type SelfReport struct {
	ID          string    `json:"id"`
	SubjectKind string    `json:"subject_kind"` // turn | proposal | item (offline)
	SubjectID   string    `json:"subject_id"`
	Agent       string    `json:"agent"`
	Model       string    `json:"model,omitempty"`
	TaskType    string    `json:"task_type,omitempty"`
	Runtime     string    `json:"runtime,omitempty"`
	SessionID   string    `json:"session_id,omitempty"`
	Confidence  *float64  `json:"confidence,omitempty"`       // 0-1
	EstimateS   float64   `json:"estimate_seconds,omitempty"` // effort estimate
	Source      string    `json:"source"`                     // live | offline
	Origin      string    `json:"origin"`                     // ligus-field | mcp-report | attributes | offline-import
	Time        time.Time `json:"time"`
}

// Claim states.
const (
	ClaimVerified     = "verified"
	ClaimContradicted = "contradicted"
	ClaimUnverifiable = "unverifiable"
)

// TargetResult is the verdict on one target of a claim.
type TargetResult struct {
	Target string `json:"target"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// Claim is an action or completion claim ("closed proposals A, B", "tests
// pass", "committed") and its verdict against the event log.
type Claim struct {
	ID          string         `json:"id"`
	SubjectKind string         `json:"subject_kind"` // turn | proposal
	SubjectID   string         `json:"subject_id"`
	Agent       string         `json:"agent"`
	Model       string         `json:"model,omitempty"`
	TaskType    string         `json:"task_type,omitempty"`
	Runtime     string         `json:"runtime,omitempty"`
	SessionID   string         `json:"session_id,omitempty"`
	Kind        string         `json:"kind"`
	Targets     []string       `json:"targets,omitempty"`
	Origin      string         `json:"origin"`
	Time        time.Time      `json:"time"`
	State       string         `json:"state"`
	Results     []TargetResult `json:"results,omitempty"`
	CheckedAt   time.Time      `json:"checked_at,omitzero"`
}

// Outcome is one measured outcome of a subject.
type Outcome struct {
	ID          string    `json:"id"`
	SubjectKind string    `json:"subject_kind"`
	SubjectID   string    `json:"subject_id"`
	Kind        string    `json:"kind"` // calibrate.Signal* kinds
	Success     bool      `json:"success"`
	Value       float64   `json:"value,omitempty"`          // e.g. edit share
	ActualS     float64   `json:"actual_seconds,omitempty"` // for effort scoring
	Source      string    `json:"source"`
	Time        time.Time `json:"time"`
	Linked      []string  `json:"linked,omitempty"` // e.g. follow-up fix turns
	// Judge outcomes record who judged and how; HumanGraded marks the
	// subset graded by a person to check the judge.
	JudgeModel         string `json:"judge_model,omitempty"`
	JudgePromptVersion string `json:"judge_prompt_version,omitempty"`
	HumanGraded        bool   `json:"human_graded,omitempty"`
}

// CalibrationRow is a self-report with every outcome of its subject.
type CalibrationRow struct {
	Report   SelfReport `json:"report"`
	Outcomes []Outcome  `json:"outcomes"`
}

// CalibrationFilter selects self-reports. Zero fields match everything.
type CalibrationFilter struct {
	Agent, Model, TaskType string
	Source                 string // live | offline | "" (both; callers must split)
	Since                  time.Time
}

// ClaimFilter selects claims.
type ClaimFilter struct {
	Agent string
	State string
	Since time.Time
	Limit int
}

// Fact is something the event log shows, used to verify claims.
type Fact struct {
	Kind    string    `json:"kind"`    // proposal | ci | commit
	Subject string    `json:"subject"` // proposal id, run/turn/commit id
	Status  string    `json:"status"`  // approved | rejected | applied | dismissed | pass | fail | committed
	Time    time.Time `json:"time"`
}

// CalibrationStore persists self-reports, claims and outcomes.
type CalibrationStore interface {
	// AppendSelfReports and AppendOutcomes are idempotent by id.
	AppendSelfReports(ctx context.Context, rs []SelfReport) error
	AppendOutcomes(ctx context.Context, os []Outcome) error
	// AppendClaims inserts claims; known ids are left as they are.
	AppendClaims(ctx context.Context, cs []Claim) error
	// SetClaimVerdicts updates the state, results and check time of claims.
	SetClaimVerdicts(ctx context.Context, cs []Claim) error
	Claims(ctx context.Context, f ClaimFilter) ([]Claim, error)
	// Calibration returns self-reports with their subjects' outcomes.
	Calibration(ctx context.Context, f CalibrationFilter) ([]CalibrationRow, error)
	// Facts returns what the log shows from since on: proposal decisions
	// (swarmwatch.proposal.decided / .applied events) and CI results
	// (swarmwatch.ci.result events), plus which fact kinds have any source.
	Facts(ctx context.Context, since time.Time) (facts []Fact, covered map[string]bool, err error)
}

// Event names and attributes facts are read from. Proposal decisions are
// what the Ligus exporter (WS5) writes; CI results and commits are written
// by a CI webhook or `swarmwatch wrap` (attributes below).
const (
	EventProposalDecided = "swarmwatch.proposal.decided"
	EventProposalApplied = "swarmwatch.proposal.applied"
	EventCIResult        = "swarmwatch.ci.result"
	EventCommit          = "swarmwatch.vcs.commit"

	AttrProposalID     = "swarmwatch.proposal.id"
	AttrProposalStatus = "swarmwatch.proposal.status"
	AttrCISubject      = "swarmwatch.ci.subject" // run, turn or commit id the result is for
	AttrCIStatus       = "swarmwatch.ci.status"  // pass | fail
	AttrCommit         = "swarmwatch.vcs.commit"

	FactProposal = "proposal"
	FactCI       = "ci"
	FactCommit   = "commit"
)
