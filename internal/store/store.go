// Package store defines swarmwatch's storage interface (DESIGN.md §7).
// Backends live in subpackages: sqlite (local and hub tiers) today,
// clickhouse later. Everything above the store — pipeline, API, cost engine
// — depends only on this interface, and the parity tests in phase 3 run the
// same fixtures against every backend.
package store

import (
	"context"
	"slices"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// SessionRef names one assembly unit (runtime + session id).
type SessionRef struct {
	Runtime   string
	SessionID string
}

// Graph is the assembled run graph for one session, as written by the
// assembler.
type Graph struct {
	Runs    []model.Run
	Edges   []model.Edge
	SpanRun map[string]string // "traceID/spanID" -> run id
	// EventRun maps event ids (as returned by SessionRecords) to run ids.
	EventRun map[string]string
	// Turns, Links and States are the session's turns, cross-run link keys
	// and per-run stall state (PLAN.md WS2), replaced with the runs.
	Turns  []model.Turn
	Links  []model.RunLink
	States []model.RunState
}

// TurnFilter selects turns for listing. Zero fields don't filter.
type TurnFilter struct {
	RunID     string
	RootID    string // every turn of every run in the tree
	AgentName string
	Runtime   string
	Outcome   model.Outcome
	Open      *bool
	Since     time.Time // turns starting at or after
	Until     time.Time // turns starting before
	Endpoint  string    // "*" = any non-empty endpoint
	Host      string    // the turn's machine (model.Turn.Host)
	HostNames []string  // other names of Host (configured aliases); any matches
	Limit     int       // default 500, max 10000
}

// StallFilter selects current stall verdicts.
type StallFilter struct {
	SubjectKind string // run | turn
	RootID      string
	Reason      model.StallReason
}

// LinkSet is the neighbourhood the cross-run pass resolves: every link of
// the touched sessions' runs, every link sharing a key with them, and every
// link of the runs that brings in (see LinkNeighbourhood).
type LinkSet struct {
	Links []model.RunLink
	// Runs is the set of runs whose cross-run parent the resolution decides.
	Runs []string
}

// OpenWork is what the stall evaluator reads on each tick.
type OpenWork struct {
	Runs  []model.RunState // runs whose status is open, stalled or abandoned
	Turns []model.Turn     // open turns
	Hosts []model.HostLiveness
}

// RunFilter selects runs for listing.
type RunFilter struct {
	RootsOnly bool
	Runtime   string
	// Host keeps runs on that machine (model.Run.Host); with RootsOnly,
	// trees with any run on it. HostNames are its other names (configured
	// aliases): a run stored under any of them matches.
	Host      string
	HostNames []string
	Since     time.Time
	// HideTests leaves out the synthetic runs install checks leave behind
	// (TestRuntimes).
	HideTests bool
	Limit     int
}

// TestRuntimes are the runtimes of the synthetic runs that install checks
// write: the Helm chart's test pod (service.name helm-test-agent) and
// swarmwatch verify. They are real rows, kept and queryable, but lists
// hide them on request.
var TestRuntimes = []string{"helm-test-agent", "swarmwatch-verify"}

// IsTestRuntime reports whether runtime is one of TestRuntimes.
func IsTestRuntime(runtime string) bool { return slices.Contains(TestRuntimes, runtime) }

// RunSummary is a run plus roll-ups over its subtree (roots only).
type RunSummary struct {
	model.Run
	Descendants int         `json:"descendants"`
	TreeUsage   model.Usage `json:"tree_usage"`
	// Health and Subagents tell root rows apart at a glance; they are
	// filled for roots only (RunFilter.RootsOnly).
	Health    *TreeHealth     `json:"health,omitempty"`
	Subagents []SubagentCount `json:"subagents,omitempty"`
	// Hosts are the machines the tree's runs came from, the root's first
	// (roots only; empty when no record named one).
	Hosts []string `json:"hosts,omitempty"`
	// Test marks a synthetic install-check run (TestRuntimes).
	Test bool `json:"test,omitempty"`
}

// MaxHealthCells caps TreeHealth.Cells; Counts always covers every run.
const MaxHealthCells = 48

// TreeHealth is the status of every run in a tree: counts per status, and
// one cell per run in start order (root first), capped at MaxHealthCells.
type TreeHealth struct {
	Counts map[model.RunStatus]int `json:"counts"`
	Cells  []model.RunStatus       `json:"cells"`
}

// SubagentCount is how many runs below a root an agent name accounts for.
type SubagentCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Tree is a run tree: every run sharing one root, and the edges among them.
type Tree struct {
	RootID string       `json:"root_id"`
	Runs   []model.Run  `json:"runs"`
	Edges  []model.Edge `json:"edges"`
}

// Store is the storage interface. Implementations must be safe for
// concurrent use.
type Store interface {
	// WriteBatch persists normalised records and returns the sessions they
	// touched. Writing the same records twice is a no-op.
	WriteBatch(ctx context.Context, b model.Batch) ([]SessionRef, error)
	// SessionRecords returns every span and event of a session; eventIDs is
	// parallel to events.
	SessionRecords(ctx context.Context, ref SessionRef) (spans []model.Span, events []model.Event, eventIDs []string, err error)
	// ReplaceGraph atomically replaces a session's runs and edges and
	// re-tags its spans and events with run ids.
	ReplaceGraph(ctx context.Context, ref SessionRef, g Graph) error

	ListRuns(ctx context.Context, f RunFilter) ([]RunSummary, error)
	GetRun(ctx context.Context, id string) (model.Run, error)
	// Tree returns the whole tree containing run id.
	Tree(ctx context.Context, id string) (Tree, error)
	RunSpans(ctx context.Context, runID string) ([]model.Span, error)

	// AppendCost appends ledger rows. Rows are never updated.
	AppendCost(ctx context.Context, recs []model.CostRecord) error
	Ledger(ctx context.Context, subjectKind, subjectID string) ([]model.CostRecord, error)

	// RecordBillingSightings records hashed billing identifiers seen at
	// ingest (docs/adr/0005): a new identifier creates an unlabelled
	// account; a known one only advances last-seen. Labels, kinds and plans
	// are never touched here.
	RecordBillingSightings(ctx context.Context, s []model.BillingSighting) error
	// BillingAccounts lists billing accounts with their identifiers.
	BillingAccounts(ctx context.Context) ([]model.BillingAccount, error)
	// LabelBillingAccount sets an account's owner-assigned label.
	LabelBillingAccount(ctx context.Context, id, label string) error

	// Run graph, phase 1 (PLAN.md WS2).

	// Turns lists turns, newest first.
	Turns(ctx context.Context, f TurnFilter) ([]model.Turn, error)
	// UpdateTurnQueues sets queue_ms and its evidence on existing turns
	// (the inferred turn ↔ endpoint join, re-run as scrapes arrive).
	UpdateTurnQueues(ctx context.Context, turns []model.Turn) error
	// Stalls lists the current stall verdicts.
	Stalls(ctx context.Context, f StallFilter) ([]model.Stall, error)
	// ReplaceStalls replaces the verdict set and applies it: open runs
	// become stalled/abandoned and open turns get their outcome; runs and
	// turns no longer in the set revert to open.
	ReplaceStalls(ctx context.Context, verdicts []model.Stall) error
	// OpenWork returns open runs, open turns and host liveness.
	OpenWork(ctx context.Context) (OpenWork, error)
	// LinkNeighbourhood returns the link keys the cross-run pass needs for
	// the given sessions, with span keys (TRACEPARENT) resolved to the runs
	// owning those spans in other sessions.
	LinkNeighbourhood(ctx context.Context, refs []SessionRef) (LinkSet, error)
	// SessionsProviding returns the sessions with a run that provides the
	// link key (e.g. run:<swarmwatch.run.id>), sorted.
	SessionsProviding(ctx context.Context, key string) ([]SessionRef, error)
	// ApplyCrossLinks replaces the cross-run edges touching runs, sets the
	// tree parent of each of runs that has no in-session parent (parents,
	// absent = none), and recomputes root ids of every affected tree.
	ApplyCrossLinks(ctx context.Context, runs []string, edges []model.Edge, parents map[string]string) error
	// RecordHostLiveness merges host heartbeats and offline marks.
	RecordHostLiveness(ctx context.Context, hs []model.HostLiveness) error
	// MetricPointsBetween returns samples of the named metrics with time in
	// [from, to], oldest first.
	MetricPointsBetween(ctx context.Context, names []string, from, to time.Time) ([]model.MetricPoint, error)

	Close() error
}

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errNotFound{}

type errNotFound struct{}

func (errNotFound) Error() string { return "not found" }

// PendingSession is a session with stored records not yet assembled.
type PendingSession struct {
	Ref      SessionRef
	Seq      int64     // generation: bumped by every write to the session
	MarkedAt time.Time // when it first became pending
}

// PendingStore persists which sessions await assembly, so a crash between
// store and assemble loses nothing (docs/adr/0006-resilience.md).
type PendingStore interface {
	// PendingSessions lists every pending session, oldest mark first.
	PendingSessions(ctx context.Context) ([]PendingSession, error)
	// PendingSeq returns a session's generation (0 when not pending).
	PendingSeq(ctx context.Context, ref SessionRef) (int64, error)
	// ClearPending clears the mark if the generation is still seq.
	ClearPending(ctx context.Context, ref SessionRef, seq int64) error
}
