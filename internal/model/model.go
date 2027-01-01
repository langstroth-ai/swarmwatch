// Package model holds swarmwatch's normalised data model: the records every
// ingest path produces and every downstream stage (run graph, cost engine,
// store, API) consumes. It has no dependencies on OTel or storage so that
// all other packages can share it without import cycles.
//
// See docs/DESIGN.md §5 for the entity definitions.
package model

import "time"

// Kind is the normalised operation a span or event represents. It follows the
// OTel GenAI operation names where they exist.
type Kind string

// Normalised kinds. Everything a source emits maps onto one of these; spans
// that map to nothing get KindOther and are kept but not interpreted.
const (
	KindInvokeAgent    Kind = "invoke_agent"    // one turn of one agent
	KindInvokeWorkflow Kind = "invoke_workflow" // a workflow run
	KindChat           Kind = "chat"            // one model call
	KindExecuteTool    Kind = "execute_tool"    // one tool call
	KindOther          Kind = "other"           // kept, not interpreted
)

// Runtime names (swarmwatch.runtime.name).
const (
	RuntimeClaudeCode = "claude-code"
	RuntimeCopilotCLI = "copilot-cli"
	RuntimeLigus      = "ligus" // Ligus; service.name hive / hive-* (its crate names) maps here too
	RuntimeUnknown    = "unknown"
	RuntimeCodex      = "codex"      // OpenAI Codex CLI (service.name codex_exec, codex_cli_rs, codex-*)
	RuntimeGeminiCLI  = "gemini-cli" // Google Gemini CLI
	// RuntimeAgy is Google Antigravity CLI (agy). It exports no OTLP of its
	// own: `swarmwatch wrap` turns its stream-json output into GenAI spans
	// with service.name agy.
	RuntimeAgy = "agy"
	// RuntimeWrap holds the exit records `swarmwatch wrap` sends for the
	// process it ran (service.name swarmwatch-wrap, session = the wrap's
	// run id). They are never assembled into runs of their own; assembly
	// applies them to the run that carries the same swarmwatch.run.id.
	RuntimeWrap = "swarmwatch-wrap"
)

// Outcome is a turn outcome (DESIGN.md §5.3).
type Outcome string

// Turn outcomes.
const (
	OutcomeUnknown   Outcome = ""
	OutcomeSuccess   Outcome = "success"
	OutcomeError     Outcome = "error"
	OutcomeEmpty     Outcome = "empty"
	OutcomeRefused   Outcome = "refused"
	OutcomeAbandoned Outcome = "abandoned"
	OutcomeTimeout   Outcome = "timeout"
)

// Usage is token usage. Zero means "not reported", not "zero tokens"; the
// Reported flag distinguishes the two.
type Usage struct {
	InputTokens      int64 `json:"input_tokens,omitempty"`
	OutputTokens     int64 `json:"output_tokens,omitempty"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int64 `json:"reasoning_tokens,omitempty"`
	// CostUSD is a runtime-reported cost estimate (e.g. Claude Code's
	// list-price cost_usd). The cost engine keeps it alongside its own figure.
	CostUSD  float64 `json:"cost_usd,omitempty"`
	Reported bool    `json:"reported,omitempty"`
}

// Add accumulates u2 into u.
func (u *Usage) Add(u2 Usage) {
	u.InputTokens += u2.InputTokens
	u.OutputTokens += u2.OutputTokens
	u.CacheReadTokens += u2.CacheReadTokens
	u.CacheWriteTokens += u2.CacheWriteTokens
	u.ReasoningTokens += u2.ReasoningTokens
	u.CostUSD += u2.CostUSD
	u.Reported = u.Reported || u2.Reported
}

// Total returns all tokens counted against a model call.
func (u Usage) Total() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// Span is one normalised span. Attributes holds the remaining, already
// redacted attributes (resource attributes are folded in under their own
// keys, span attributes win on collision).
type Span struct {
	TraceID      string            `json:"trace_id"`
	SpanID       string            `json:"span_id"`
	ParentSpanID string            `json:"parent_span_id,omitempty"`
	Name         string            `json:"name"`
	Kind         Kind              `json:"kind"`
	Runtime      string            `json:"runtime"`
	SessionID    string            `json:"session_id,omitempty"`
	AgentID      string            `json:"agent_id,omitempty"`        // runtime's own agent instance id
	ParentAgent  string            `json:"parent_agent_id,omitempty"` // runtime's parent agent id
	AgentName    string            `json:"agent_name,omitempty"`
	Model        string            `json:"model,omitempty"`
	ToolName     string            `json:"tool_name,omitempty"`
	Start        time.Time         `json:"start"`
	End          time.Time         `json:"end"`
	StatusError  bool              `json:"status_error,omitempty"`
	Outcome      Outcome           `json:"outcome,omitempty"`
	Usage        Usage             `json:"usage"`
	Attributes   map[string]string `json:"attributes,omitempty"`
}

// ErrorTypeAttr is the attribute normalisation sets to a short,
// machine-readable error class (OTel error.type: an HTTP status code, an
// API error code, or a runtime error class) on failed records.
const ErrorTypeAttr = "error.type"

// Event is one normalised log record / event (e.g. claude_code.api_request).
// Span events that carry a signal (e.g. Copilot's session.shutdown) are
// normalised into Events too, with the span's trace and span id.
//
// Usage.Reported is set only on events that each stand for exactly one
// model call (claude_code.api_request, codex.sse_event response.completed,
// gemini_cli.api_response), so consumers can count them without knowing
// runtime event names.
type Event struct {
	Name        string            `json:"name"`
	Runtime     string            `json:"runtime"`
	Time        time.Time         `json:"time"`
	TraceID     string            `json:"trace_id,omitempty"`
	SpanID      string            `json:"span_id,omitempty"`
	SessionID   string            `json:"session_id,omitempty"`
	AgentID     string            `json:"agent_id,omitempty"`
	ParentAgent string            `json:"parent_agent_id,omitempty"`
	Model       string            `json:"model,omitempty"`
	Outcome     Outcome           `json:"outcome,omitempty"` // how a model/tool call ended; empty if not an outcome event
	Usage       Usage             `json:"usage"`
	Attributes  map[string]string `json:"attributes,omitempty"`
}

// MetricPoint is one normalised metric sample. Counters are stored as the
// reported value (cumulative or delta per Temporality) — consumers must not
// sum cumulative points.
type MetricPoint struct {
	Name        string            `json:"name"`
	Runtime     string            `json:"runtime"`
	Time        time.Time         `json:"time"`
	Value       float64           `json:"value"`
	Temporality string            `json:"temporality,omitempty"` // "delta", "cumulative", "" (gauge)
	Labels      map[string]string `json:"labels,omitempty"`
	// Scraped marks a point read from a configured Prometheus scrape
	// target, whose labels the exporter names (redact applies the scrape
	// label policy instead of the OTLP label allowlist). It is set by the
	// scrapers only, never from received data, and is not stored.
	Scraped bool `json:"-"`
}

// Batch is what one ingest request normalises into.
type Batch struct {
	Spans   []Span
	Events  []Event
	Metrics []MetricPoint
}

// Empty reports whether the batch has no records.
func (b Batch) Empty() bool { return len(b.Spans)+len(b.Events)+len(b.Metrics) == 0 }

// RunStatus is the lifecycle state of a run.
type RunStatus string

// Run statuses.
const (
	RunOpen      RunStatus = "open"
	RunDone      RunStatus = "done"
	RunError     RunStatus = "error"
	RunAbandoned RunStatus = "abandoned"
	RunStalled   RunStatus = "stalled"
)

// Run is a node in the run graph: one agent working on one task
// (DESIGN.md §5.2). Runs contain turns; workflow runs and stages are runs too.
type Run struct {
	ID        string `json:"id"`
	RootID    string `json:"root_id"`
	ParentID  string `json:"parent_id,omitempty"`
	Runtime   string `json:"runtime"`
	SessionID string `json:"session_id,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	AgentName string `json:"agent_name,omitempty"`
	// Host is the machine the run's records came from: the name the
	// sender chose (swarmwatch.host.name), else the OTel resource
	// host.name, else the host id (swarmwatch.host.id, host.id).
	Host string `json:"host,omitempty"`
	// HostSource is how Host was decided (HostSource*); display only.
	HostSource string    `json:"host_source,omitempty"`
	Status     RunStatus `json:"status"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Turns      int       `json:"turns"`
	ToolCalls  int       `json:"tool_calls"`
	Models     []string  `json:"models,omitempty"`
	Usage      Usage     `json:"usage"` // self usage (this run only)
	UpdatedAt  time.Time `json:"updated_at"`
}

// EdgeKind is the type of a run-graph edge.
type EdgeKind string

// Edge kinds (DESIGN.md §5.2).
const (
	EdgeSpawn   EdgeKind = "spawn"
	EdgeHandoff EdgeKind = "handoff"
	EdgeStage   EdgeKind = "stage"
	EdgeGate    EdgeKind = "gate"
	EdgeRetry   EdgeKind = "retry"
	// EdgeStigmergy is inferred coordination through the workspace: one
	// agent changed what another had just changed, with no explicit
	// hand-off (bee-inspired-design §8; computed by internal/colony).
	EdgeStigmergy EdgeKind = "stigmergy"
	// EdgeAlternative joins a proposal set (a decision node) to each of its
	// alternatives, and EdgeStop marks a stop signal against an
	// alternative (bee-inspired-design §1; computed by internal/colony).
	EdgeAlternative EdgeKind = "alternative"
	EdgeStop        EdgeKind = "stop"
)

// Evidence is how an edge was established; see docs/adr/0003.
type Evidence string

// Evidence levels, strongest first.
const (
	EvidenceTrace    Evidence = "trace"    // span parent/child or span link
	EvidenceExplicit Evidence = "explicit" // an id the source stamped (parent_agent_id, reply_to)
	EvidenceInferred Evidence = "inferred" // heuristic (time window, name match)
)

// Edge connects two runs.
type Edge struct {
	From       string   `json:"from"`
	To         string   `json:"to"`
	Kind       EdgeKind `json:"kind"`
	Evidence   Evidence `json:"evidence"`
	Confidence float64  `json:"confidence"`
	Reason     string   `json:"reason,omitempty"` // human-readable: which signal produced it
	// Hand-off wait (PLAN.md WS2, bee-inspired-design §3): when the
	// upstream output was ready and when downstream claimed it. Zero when
	// unknown; WaitMS is set only when both are known.
	ReadyAt   time.Time `json:"ready_at,omitzero"`
	ClaimedAt time.Time `json:"claimed_at,omitzero"`
	WaitMS    int64     `json:"wait_ms,omitempty"`
}

// BillingModel is one of the three cost families (DESIGN.md §8).
type BillingModel string

// Billing models.
const (
	BillingMetered      BillingModel = "metered"
	BillingSubscription BillingModel = "subscription"
	BillingCompute      BillingModel = "compute"
)

// CostRecord is one append-only ledger row (DESIGN.md §8).
type CostRecord struct {
	ID           string       `json:"id"`
	SubjectKind  string       `json:"subject_kind"` // turn, run, agent, host
	SubjectID    string       `json:"subject_id"`
	BillingModel BillingModel `json:"billing_model"`
	Quantity     float64      `json:"quantity"`
	Unit         string       `json:"unit"` // tokens, kWh, requests, ...
	Rate         float64      `json:"rate"`
	AmountUSD    float64      `json:"amount_usd"`
	Confidence   float64      `json:"confidence"`
	Source       string       `json:"source"` // price-table version, runtime estimate, ...
	Start        time.Time    `json:"start"`
	End          time.Time    `json:"end"`
	Corrects     string       `json:"corrects,omitempty"` // id of the row this one corrects
	// BillingAccountID links the row to the billing account that paid for
	// it (docs/adr/0005); empty when the source carried no account
	// identifier.
	BillingAccountID string `json:"billing_account_id,omitempty"`

	// Ledger detail (PLAN.md WS3; written by internal/ledger). All
	// optional: rows from AppendCost leave them empty.

	// LedgerKey identifies what a row prices (one model call, one host's
	// energy window share, an idle bucket). The first row for a key and
	// every correction of it share the key; the effective row is the one
	// no other row corrects.
	LedgerKey string `json:"ledger_key,omitempty"`
	Runtime   string `json:"runtime,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	Model     string `json:"model,omitempty"`
	AgentName string `json:"agent_name,omitempty"`
	Host      string `json:"host,omitempty"` // local-compute host for compute rows
	// Bucket is "" for attributed rows and "idle" for a host's idle energy.
	Bucket string `json:"bucket,omitempty"`
	// APIEquivUSD is tokens × list price. For metered rows it equals
	// AmountUSD; for subscription rows it is the "API-equivalent value",
	// labelled separately and never summed with spend (DESIGN.md §8.2).
	APIEquivUSD float64 `json:"api_equiv_usd,omitempty"`
	// RuntimeEstimateUSD is the runtime's own cost estimate for the same
	// call (Claude Code cost_usd), kept to show the delta (DESIGN.md §8.1).
	RuntimeEstimateUSD float64 `json:"runtime_estimate_usd,omitempty"`
	HasEstimate        bool    `json:"has_estimate,omitempty"`
	// PlanUnits are units consumed against a plan window (Copilot AI
	// credits) in PlanUnit.
	PlanUnits float64 `json:"plan_units,omitempty"`
	PlanUnit  string  `json:"plan_unit,omitempty"`
	KWh       float64 `json:"kwh,omitempty"`
	// Tokens is the call's token usage (Tokens.CostUSD unused).
	Tokens Usage `json:"tokens,omitzero"`
}

// Cost-ledger buckets.
const (
	BucketIdle = "idle"
)

// BillingAccountAttr is the attribute redaction sets on spans, events and
// metric points in place of a raw provider account identifier. Its value is
// a BillingAccount.ID (docs/adr/0005).
const BillingAccountAttr = "swarmwatch.billing_account.id"

// BillingAccountKind is how a billing account charges (docs/adr/0005).
type BillingAccountKind string

// Billing account kinds. Auto-discovered accounts start as unknown until an
// admin sets the kind.
const (
	BillingKindUnknown          BillingAccountKind = "unknown"
	BillingKindMeteredAPI       BillingAccountKind = "metered-api"
	BillingKindSubscriptionPlan BillingAccountKind = "subscription-plan"
	BillingKindSeat             BillingAccountKind = "seat"
	BillingKindLocalCompute     BillingAccountKind = "local-compute"
)

// BillingIdentifier is one provider identifier of a billing account, held
// only as a keyed hash. Hash never leaves the receiver process in API
// output (json:"-"); views show the account id or label instead.
type BillingIdentifier struct {
	Type       string `json:"type"` // e.g. anthropic.organization_id
	Hash       string `json:"-"`    // hex HMAC-SHA256 under the install/tenant key
	KeyVersion int    `json:"key_version"`
}

// BillingAccount is a provider-agnostic account that pays for model or
// compute usage (docs/adr/0005). It never holds a raw provider identifier.
type BillingAccount struct {
	ID          string              `json:"id"` // "ba_" + hash prefix of its first identifier
	Provider    string              `json:"provider"`
	Kind        BillingAccountKind  `json:"kind"`
	Label       string              `json:"label,omitempty"` // owner-assigned, e.g. "Work Team API"
	Plan        string              `json:"plan,omitempty"`
	PriceSource string              `json:"price_source,omitempty"`
	MergedInto  string              `json:"merged_into,omitempty"`
	Identifiers []BillingIdentifier `json:"identifiers,omitempty"`
	FirstSeen   time.Time           `json:"first_seen"`
	LastSeen    time.Time           `json:"last_seen"`
}

// BillingSighting is one observation of a hashed provider identifier,
// produced by redaction and recorded by the store.
type BillingSighting struct {
	AccountID  string
	Provider   string
	Identifier BillingIdentifier
	Time       time.Time
}

// Sources of a run's or turn's host name (Run.HostSource, Turn.HostSource;
// internal/hostattr). Host attribution is display only.
const (
	HostSourceSender = "sender" // the records named the machine
	HostSourceToken  = "token"  // the authenticating ingest token declares it
	HostSourceAlias  = "alias"  // a configured alias renamed it
)
