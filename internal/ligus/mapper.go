package ligus

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// The mapper turns ligus.facts.v1 lines (facts.go) into swarmwatch records
// (docs/DESIGN.md §6.3):
//
//   - immutable spans and events, written once through the ingest pipeline
//     with runtime=ligus: a turn span (invoke_agent) when a reply is seen
//     complete or is abandoned, a workflow span and stage spans
//     (invoke_workflow) when they end, and swarmwatch.turn.* /
//     swarmwatch.proposal.* / swarmwatch.workflow.* events as things change;
//   - mutable entity rows (store.LigusUpdate) for turns, proposals,
//     workflow and stage runs, hosts, agents, and edge hints.
//
// State facts are observations of Ligus's own projection, so the mapper
// never folds events: it compares each observation with the previous one
// and reports what changed, at the entity's own time when the fact carries
// one, else at the observation time.
//
// Run ids match the assembler's keys (rungraph.RunID of
// "ligus|<chat>|agent|<agent id>", or "|main" for the chat's primary
// runtime), so rows, hints and assembled runs line up. Every Ligus identity
// (agent, device, host, lease holder, workspace) is replaced by its keyed
// pseudonym as it is decoded (pseudo.go).

// Proposal statuses as Ligus's fold derives them.
const (
	ProposalOpen     = "open"
	ProposalApproved = "approved"
	ProposalRejected = "rejected"
	ProposalApplied  = "applied"
)

// Workflow and stage runs are given synthetic agent ids so the assembler
// makes them runs of their own.
func workflowAgent(runID string) string      { return "workflow:" + runID }
func stageAgent(runID, nodeID string) string { return "stage:" + runID + "/" + nodeID }

// runKey mirrors the assembler's run keys (rungraph.Assemble): workflow
// and stage spans carry swarmwatch.workflow.run_id / stage.id, so the
// assembler keys them as "workflow|<run>" and "stage|<run>/<node>", not by
// agent id.
func runKey(chat, agentID string) string {
	prefix := model.RuntimeLigus + "|" + chat + "|"
	switch {
	case agentID == "":
		return prefix + "main"
	case strings.HasPrefix(agentID, "stage:"):
		return prefix + "stage|" + strings.TrimPrefix(agentID, "stage:")
	case strings.HasPrefix(agentID, "workflow:"):
		return prefix + "workflow|" + strings.TrimPrefix(agentID, "workflow:")
	}
	return prefix + "agent|" + agentID
}

// RunIDFor returns the swarmwatch run id of an agent's work in a chat
// (agentID empty = the chat's primary runtime).
func RunIDFor(chat, agentID string) string { return rungraph.RunID(runKey(chat, agentID)) }

func hexHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}

func chatTrace(chat string) string { return hexHash("ligus|chat|"+chat, 32) }

// TurnSpanID is the span id of a Ligus turn's invoke_agent span. The turn's
// id (swarmwatch.turn.id) is the Ligus message id, as the run graph expects
// of sources with their own turn ids; LigusTurn.SpanID maps it to the span
// id for joins keyed by span (e.g. cost-ledger rows).
func TurnSpanID(messageID string) string { return spanOf("turn|" + messageID) }
func wfTrace(run string) string          { return hexHash("ligus|workflow|"+run, 32) }
func spanOf(s string) string             { return hexHash("ligus|span|"+s, 16) }

// MapperConfig tunes the mapper.
type MapperConfig struct {
	// StaleAfter finalises an in-flight reply as abandoned when its output
	// has not grown for this long (default 10 min: Ligus serve's
	// STREAM_STALE_SECS).
	StaleAfter time.Duration
	// Retention is how long finished turns, proposals and workflow runs
	// stay in the mapper state (default store.DefaultRetention.Raw, 30
	// days). Their rows stay in the store until its retention pass prunes
	// them (store.Maintainer.Prune). The state is also capped in size
	// (bounds.go).
	Retention time.Duration
	// HashKey keys the pseudonyms and the opaque hash of non-identifier
	// values. Production derives it from the install salt (IdentKey).
	HashKey []byte
}

// IdentKey derives MapperConfig.HashKey from the install salt.
func IdentKey(salt string) []byte {
	h := hmac.New(sha256.New, []byte(salt))
	h.Write([]byte("swarmwatch/ligus-ident/v1"))
	return h.Sum(nil)
}

func (c MapperConfig) withDefaults() MapperConfig {
	if c.StaleAfter <= 0 {
		c.StaleAfter = 10 * time.Minute
	}
	if c.Retention <= 0 {
		c.Retention = store.DefaultRetention.Raw
		if c.Retention <= 0 {
			c.Retention = 30 * 24 * time.Hour
		}
	}
	return c
}

// measure is a turn's measurement fact (recorded by the device that ran it).
type measure struct {
	At       time.Time         `json:"t"`
	Duration int64             `json:"d,omitempty"`
	Error    bool              `json:"e,omitempty"`
	Tags     map[string]string `json:"tg,omitempty"`
}

type turnState struct {
	Row     store.LigusTurn   `json:"row"`
	Done    bool              `json:"d,omitempty"`
	LastAct time.Time         `json:"la"`
	Size    int64             `json:"sz,omitempty"`
	Tools   int64             `json:"tl,omitempty"`
	Tags    map[string]string `json:"tg,omitempty"`
	Measure *measure          `json:"m,omitempty"`
}

type propState struct {
	Row       store.LigusProposal `json:"row"`
	SetID     string              `json:"s,omitempty"`
	TaskClass string              `json:"k,omitempty"`
	Reverted  bool                `json:"rv,omitempty"`
	Stale     bool                `json:"st,omitempty"`
}

type stageState struct {
	Row       store.LigusStageRun `json:"row"`
	DependsOn []string            `json:"dep,omitempty"`
}

type wfState struct {
	Row    store.LigusWorkflowRun `json:"row"`
	Stages map[string]*stageState `json:"stages"`
}

type agentState struct {
	Row store.LigusAgent `json:"row"`
	Seq int64            `json:"q"`
}

type hostState struct {
	Row store.LigusHost `json:"row"`
	Seq int64           `json:"q"`
}

type leaseState struct {
	Holder   string    `json:"h"`
	Epoch    uint64    `json:"e"`
	LeaseMS  uint64    `json:"l"`
	Released bool      `json:"r,omitempty"`
	At       time.Time `json:"t"`
}

// Position is where the source resumes: the facts cursor from the last
// export's cursor line, plus a byte offset or file name for file sources.
type Position struct {
	Cursor string `json:"c,omitempty"`
	Offset int64  `json:"o,omitempty"`
	File   string `json:"f,omitempty"`
	Head   string `json:"h,omitempty"` // FileSource: fingerprint of the file's head
}

type foldState struct {
	Latest    time.Time              `json:"latest"`
	Pos       Position               `json:"pos"`
	Turns     map[string]*turnState  `json:"turns"`
	Pending   map[string]*measure    `json:"pending"` // turn measurements whose reply is not seen yet
	Proposals map[string]*propState  `json:"proposals"`
	Workflows map[string]*wfState    `json:"workflows"`
	Agents    map[string]*agentState `json:"agents"`    // ws|id
	Hosts     map[string]*hostState  `json:"hosts"`     // ws|id
	AgentSeq  map[string]int64       `json:"agent_seq"` // ws -> latest roster observation
	HostSeq   map[string]int64       `json:"host_seq"`  // ws -> latest hosts observation
	Leases    map[string]leaseState  `json:"leases"`    // scope|scope id
	Beats     map[string][]string    `json:"beats"`     // scope|scope id -> recent beat numbers
}

func newFoldState() foldState {
	return foldState{
		Turns: map[string]*turnState{}, Pending: map[string]*measure{}, Proposals: map[string]*propState{},
		Workflows: map[string]*wfState{}, Agents: map[string]*agentState{}, Hosts: map[string]*hostState{},
		AgentSeq: map[string]int64{}, HostSeq: map[string]int64{}, Leases: map[string]leaseState{}, Beats: map[string][]string{},
	}
}

// Mapper maps facts into swarmwatch records. It is not safe for concurrent
// use.
type Mapper struct {
	cfg MapperConfig
	st  foldState

	batch model.Batch
	upd   pendingUpdate
	// Workspaces whose roster or hosts were observed in the current read.
	rosterSeen, hostsSeen map[string]bool
	counts                map[string]int
	applied               int // facts applied, for capCheckEvery
}

type pendingUpdate struct {
	turns     map[string]store.LigusTurn
	proposals map[string]store.LigusProposal
	wfs       map[string]store.LigusWorkflowRun
	stages    map[string]store.LigusStageRun
	hosts     map[string]store.LigusHost
	agents    map[string]store.LigusAgent
	edges     map[string]store.LigusEdgeHint
}

func newPending() pendingUpdate {
	return pendingUpdate{
		turns: map[string]store.LigusTurn{}, proposals: map[string]store.LigusProposal{},
		wfs: map[string]store.LigusWorkflowRun{}, stages: map[string]store.LigusStageRun{},
		hosts: map[string]store.LigusHost{}, agents: map[string]store.LigusAgent{}, edges: map[string]store.LigusEdgeHint{},
	}
}

// NewMapper returns an empty mapper.
func NewMapper(cfg MapperConfig) *Mapper {
	m := &Mapper{cfg: cfg.withDefaults(), st: newFoldState(), upd: newPending()}
	m.resetRead()
	return m
}

func (m *Mapper) resetRead() {
	m.rosterSeen, m.hostsSeen = map[string]bool{}, map[string]bool{}
}

// MarshalState serialises the mapper state (for the exporter checkpoint),
// first pruning finished entries older than the retention.
func (m *Mapper) MarshalState() ([]byte, error) {
	m.prune()
	return json.Marshal(m.st)
}

// UnmarshalState restores a state written by MarshalState (nil or empty
// starts over) and drops anything produced since the last Take.
func (m *Mapper) UnmarshalState(b []byte) error {
	st := newFoldState()
	if len(b) > 0 {
		if err := json.Unmarshal(b, &st); err != nil {
			return err
		}
	}
	def := newFoldState()
	if st.Turns == nil {
		st.Turns = def.Turns
	}
	if st.Pending == nil {
		st.Pending = def.Pending
	}
	if st.Proposals == nil {
		st.Proposals = def.Proposals
	}
	if st.Workflows == nil {
		st.Workflows = def.Workflows
	}
	if st.Agents == nil {
		st.Agents = def.Agents
	}
	if st.Hosts == nil {
		st.Hosts = def.Hosts
	}
	if st.AgentSeq == nil {
		st.AgentSeq = def.AgentSeq
	}
	if st.HostSeq == nil {
		st.HostSeq = def.HostSeq
	}
	if st.Leases == nil {
		st.Leases = def.Leases
	}
	if st.Beats == nil {
		st.Beats = def.Beats
	}
	m.st = st
	m.batch, m.upd = model.Batch{}, newPending()
	m.resetRead()
	return nil
}

// Position returns where the source resumes.
func (m *Mapper) Position() Position { return m.st.Pos }

// SetPosition records where the source resumes (saved with the state).
func (m *Mapper) SetPosition(p Position) { m.st.Pos = p }

// Counts returns how many facts of each kind were applied ("" counts
// kinds this reader doesn't know), and resets the counts.
func (m *Mapper) Counts() map[string]int {
	c := m.counts
	m.counts = nil
	return c
}

// Take returns and clears everything produced since the last Take.
func (m *Mapper) Take() (model.Batch, store.LigusUpdate) {
	b := m.batch
	var u store.LigusUpdate
	for _, k := range sortedKeys(m.upd.turns) {
		u.Turns = append(u.Turns, m.upd.turns[k])
	}
	for _, k := range sortedKeys(m.upd.proposals) {
		u.Proposals = append(u.Proposals, m.upd.proposals[k])
	}
	for _, k := range sortedKeys(m.upd.wfs) {
		u.WorkflowRuns = append(u.WorkflowRuns, m.upd.wfs[k])
	}
	for _, k := range sortedKeys(m.upd.stages) {
		u.StageRuns = append(u.StageRuns, m.upd.stages[k])
	}
	for _, k := range sortedKeys(m.upd.hosts) {
		u.Hosts = append(u.Hosts, m.upd.hosts[k])
	}
	for _, k := range sortedKeys(m.upd.agents) {
		u.Agents = append(u.Agents, m.upd.agents[k])
	}
	for _, k := range sortedKeys(m.upd.edges) {
		u.Edges = append(u.Edges, m.upd.edges[k])
	}
	m.batch = model.Batch{}
	m.upd = newPending()
	return b, u
}

func sortedKeys[V any](mp map[string]V) []string {
	ks := make([]string, 0, len(mp))
	for k := range mp {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// Apply maps one fact. Kinds this reader doesn't know are counted and
// ignored: a schema version may gain kinds, while an unknown schema was
// already refused by DecodeFact. It returns the facts cursor when f is a
// cursor line.
func (m *Mapper) Apply(f Fact) (cursor string) {
	if at := f.At(); at.After(m.st.Latest) {
		m.st.Latest = at
	}
	kind := f.Kind
	switch f.Kind {
	case FactReply:
		m.reply(f)
	case FactTurn:
		m.turnMeasure(f)
	case FactProposal:
		m.proposal(f)
	case FactWorkflowRun:
		m.workflowRun(f)
	case FactWorkflowStage:
		m.workflowStage(f)
	case FactAgent:
		m.agent(f)
	case FactHost:
		m.host(f)
	case FactLease:
		m.lease(f)
	case FactGuardSignal:
		m.signal(f)
	case FactTouch, FactProgress, FactEdgeWait, FactRouteStop:
		m.flow(f)
	case FactToolCall:
		// Ligus MCP tool audit rows: no swarmwatch consumer yet.
	case FactCursor:
		cursor = f.str("ligus.cursor")
	default:
		kind = ""
	}
	if m.counts == nil {
		m.counts = map[string]int{}
	}
	m.counts[kind]++
	if m.applied++; m.applied%capCheckEvery == 0 {
		m.enforceCaps()
	}
	return cursor
}

// EndRead closes one read of the source: agents and hosts missing from a
// workspace's latest roster observation are marked removed.
func (m *Mapper) EndRead() {
	for _, k := range sortedKeys(m.st.Agents) {
		a := m.st.Agents[k]
		if m.rosterSeen[a.Row.WorkspaceID] && a.Seq < m.st.AgentSeq[a.Row.WorkspaceID] && !a.Row.Removed {
			a.Row.Removed = true
			m.upd.agents[k] = a.Row
		}
	}
	for _, k := range sortedKeys(m.st.Hosts) {
		h := m.st.Hosts[k]
		if m.hostsSeen[h.Row.WorkspaceID] && h.Seq < m.st.HostSeq[h.Row.WorkspaceID] && !h.Row.Removed {
			h.Row.Removed = true
			m.upd.hosts[k] = h.Row
		}
	}
	m.resetRead()
}

// ---- Identity and value helpers --------------------------------------------

// ws is a fact's workspace: the pseudonym of Ligus's workspace id hash.
func (m *Mapper) ws(f Fact) string { return m.pid(f.str("ligus.workspace.id_hash")) }

// uuidAttr returns a UUID attribute, "" for anything else.
func uuidAttr(f Fact, k string) string {
	if s := f.str(k); IsUUID(s) {
		return strings.ToLower(s)
	}
	return ""
}

// agentOf pseudonymises a fact's agent key: "" for the chat's primary
// runtime (or no agent), else the agent's pseudonym.
func (m *Mapper) agentOf(f Fact) string {
	k := m.agentKey(f.str("ligus.agent.key"))
	if k == PrimaryAgent {
		return ""
	}
	return k
}

func ms64(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }
func u64(v uint64) string         { return strconv.FormatUint(v, 10) }
func i64(v int64) string          { return strconv.FormatInt(v, 10) }

// out emits one Ligus event.
func (m *Mapper) out(name, session, agent string, at time.Time, a map[string]string) {
	m.batch.Events = append(m.batch.Events, model.Event{
		Name: name, Runtime: model.RuntimeLigus, Time: at, SessionID: session, AgentID: agent, Attributes: a,
	})
}

func (m *Mapper) edge(chat string, e model.Edge) {
	m.upd.edges[e.From+"|"+e.To+"|"+string(e.Kind)] = store.LigusEdgeHint{Edge: e, SessionID: chat}
}

func copyAttrs(a map[string]string) map[string]string {
	out := make(map[string]string, len(a)+2)
	for k, v := range a {
		out[k] = v
	}
	return out
}

func withTags(a, tags map[string]string) map[string]string {
	for k, v := range tags {
		a[k] = v
	}
	return a
}

// ---- Pruning ---------------------------------------------------------------

func (m *Mapper) prune() {
	defer m.enforceCaps()
	if m.st.Latest.IsZero() {
		return
	}
	cut := m.st.Latest.Add(-m.cfg.Retention)
	for id, t := range m.st.Turns {
		if t.Done && t.LastAct.Before(cut) && t.Row.CreatedAt.Before(cut) {
			delete(m.st.Turns, id)
		}
	}
	for id, p := range m.st.Pending {
		if p.At.Before(cut) {
			delete(m.st.Pending, id)
		}
	}
	for id, ps := range m.st.Proposals {
		r := ps.Row
		settled := r.Status != ProposalOpen || r.Dismissed || r.SupersededBy != ""
		if settled && r.CreatedAt.Before(cut) && (r.DecidedAt.IsZero() || r.DecidedAt.Before(cut)) {
			delete(m.st.Proposals, id)
		}
	}
	for id, w := range m.st.Workflows {
		if !w.Row.EndedAt.IsZero() && w.Row.EndedAt.Before(cut) {
			delete(m.st.Workflows, id)
		}
	}
	for k, l := range m.st.Leases {
		if l.At.Before(cut) {
			delete(m.st.Leases, k)
			delete(m.st.Beats, k)
		}
	}
}
