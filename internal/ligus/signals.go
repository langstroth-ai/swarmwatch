package ligus

import (
	"math"
	"strconv"
	"time"
)

// Guard signals: device-local, content-free records of what the workspace's
// guards and coordinators did on the exporting device (lease heartbeats and
// receipts, boundary decisions, tool selection, hygiene catches, worktree
// states, progress, throttles), exported as `guardSignal` facts with one
// `ligus.signal.<field>` attribute per field. Never synced: a device sees
// only its own.

// Signal kinds (ligus.signal.kind).
const (
	SignalHeartbeat     = "coordinatorHeartbeat"
	SignalReceived      = "coordinatorReceived"
	SignalLeaseFenced   = "leaseFenced"
	SignalGuardDecision = "guardDecision"
	SignalToolsSelected = "toolsSelected"
	SignalHygiene       = "hygiene"
	SignalWorktreeState = "worktreeState"
	SignalProgress      = "progress"
	SignalThrottle      = "throttle"
)

// sig reads a guard signal's fields.
type sig struct{ f Fact }

func (s sig) str(k string) string { return s.f.str("ligus.signal." + k) }

// scopeID is the signal's pseudonymised scope id: the hash form
// (scope_id_hash, a workspace scope in newer exports) or the raw id.
func (s sig) scopeID(m *Mapper, scope string) string {
	return m.scopeID(scope, s.str("scope_id_hash"), s.str("scope_id"))
}

func (s sig) u(k string) uint64 { return uint64(s.f.int("ligus.signal." + k)) }

func (m *Mapper) signal(f Fact) {
	s := sig{f}
	at := f.At()
	ws := m.ws(f)
	switch s.str("kind") {
	case SignalHeartbeat:
		scope := leaseScope(s.str("scope"))
		if scope == "" || s.scopeID(m, scope) == "" {
			return
		}
		m.beat(scope, s, at, ws, false)
	case SignalReceived:
		scope := leaseScope(s.str("scope"))
		if scope == "" || s.scopeID(m, scope) == "" {
			return
		}
		key := scope + "|" + s.scopeID(m, scope)
		// Heartbeats are recorded only on the holder's device: a member's
		// exporter sees receipts for beats it has no heartbeat for. The
		// receipt proves the beat, so it stands in for it (marked
		// inferred), with the lease length of the latest claim.
		if !m.seenBeat(key, beatSeq(s.u("epoch"), s.u("beat"))) {
			m.beat(scope, s, at, ws, true)
		}
		m.out(EventCoordReceived, "", "", at, map[string]string{
			AttrCoordScope: scope, AttrCoordScopeID: s.scopeID(m, scope), AttrCoordBeat: beatSeq(s.u("epoch"), s.u("beat")),
			AttrCoordMember: m.pid(s.str("member_hash")), AttrCoordHolder: m.pid(s.str("holder_hash")), AttrCoordEpoch: u64(s.u("epoch")),
			AttrWorkspace: ws,
		})
	case SignalLeaseFenced:
		if scope := leaseScope(s.str("scope")); scope != "" {
			m.out(EventLeaseFenced, "", "", at, map[string]string{
				AttrCoordScope: scope, AttrCoordScopeID: s.scopeID(m, scope), AttrCoordHolder: m.pid(s.str("holder_hash")),
				AttrCoordEpoch: u64(s.u("epoch")), "ligus.coordinator.current_epoch": u64(s.u("current_epoch")), AttrWorkspace: ws,
			})
		}
	case SignalGuardDecision:
		verdict := oneOf(s.str("verdict"), set("accept", "reject"), "")
		if verdict == "" {
			return
		}
		gate := oneOf(snake(s.str("gate")), set("device_join", "sync_event", "tool_call", "mcp_tool", "egress", "presence"), "other")
		a := map[string]string{
			AttrGuardGate:    gate,
			AttrGuardVerdict: verdict, AttrGuardSubject: oneOf(s.str("subject"), set("nestmate", "stranger", "unknown"), "unknown"),
			AttrGuardReason: GuardReason(s.str("reason")), AttrWorkspace: ws,
		}
		if src := m.guardSource(gate, s.str("source_hash"), s.str("source")); src != "" {
			a[AttrGuardSource] = src
		}
		m.out(EventGuardDecision, "", "", at, a)
	case SignalToolsSelected:
		m.out(EventToolsSelected, "", "", at, map[string]string{
			AttrToolServer: m.toolServer(s), AttrToolsOffered: u64(s.u("offered")), AttrToolsDroppedCap: u64(s.u("dropped_cap")),
			AttrToolsDroppedColl: u64(s.u("dropped_collision")), "ligus.tools.dropped_policy": u64(s.u("dropped_policy")), AttrWorkspace: ws,
		})
	case SignalHygiene:
		n := uint64(1)
		if f.has("ligus.signal.count") {
			n = s.u("count")
		}
		m.out(EventHygiene, "", "", at, map[string]string{
			AttrHygieneKind: oneOf(snake(s.str("hygiene_kind")), set("redaction", "injection_detected", "egress_blocked", "secret_in_diff",
				"envelope_tightened", "ci_config_changed", "proposal_stale"), "other"),
			AttrHygieneCount: u64(n), AttrWorkspace: ws,
		})
	case SignalWorktreeState:
		st := oneOf(s.str("state"), set("active", "stale", "abandoned", "removed"), "")
		if st == "" {
			return
		}
		a := map[string]string{AttrWorktreeState: st, AttrWorkspace: ws}
		if k := opaqueKey(s.str("repo_key")); k != "" {
			a[AttrRepoKey] = k
		}
		m.out(EventWorktreeState, "", "", at, a)
	case SignalProgress:
		units := f.num("ligus.signal.units")
		chat := uuidAttr(f, "ligus.chat.id")
		if units <= 0 || math.IsInf(units, 0) || chat == "" {
			return
		}
		a := map[string]string{AttrProgressUnits: strconv.FormatFloat(units, 'f', -1, 64), AttrWorkspace: ws}
		if k := oneOf(snake(s.str("progress_kind")), progressKinds, ""); k != "" {
			a[AttrProgressKind] = k
		}
		// No agent on the signal: the chat's primary run.
		m.out(EventProgress, chat, "", at, a)
	case SignalThrottle:
		m.out(EventThrottle, "", "", at, map[string]string{
			AttrRuntimeID: m.ident(s.str("runtime_id")), "ligus.throttle.priority": m.ident(s.str("priority")),
			"ligus.throttle.utilization_pct": u64(s.u("utilization_pct")), "ligus.throttle.threshold_pct": u64(s.u("threshold_pct")),
			"ligus.throttle.deferred": strconv.FormatBool(f.flag("ligus.signal.deferred")), AttrWorkspace: ws,
		})
	}
}

// toolServer is an MCP server: Ligus's hash of its name (pseudonymised) or
// the name checked like any id.
func (m *Mapper) toolServer(s sig) string {
	if h := s.str("server_hash"); h != "" {
		return m.pid(h)
	}
	return m.ident(s.str("server"))
}

// beat emits a heartbeat and remembers its number for the scope.
func (m *Mapper) beat(scope string, s sig, at time.Time, ws string, inferred bool) {
	id := s.scopeID(m, scope)
	key := scope + "|" + id
	epoch := s.u("epoch")
	seq := beatSeq(epoch, s.u("beat"))
	bs := append(m.st.Beats[key], seq)
	if len(bs) > maxBeatsKept {
		bs = bs[len(bs)-maxBeatsKept:]
	}
	m.st.Beats[key] = bs
	holder := m.pid(s.str("holder_hash"))
	lease := s.u("lease_ms")
	if l, ok := m.st.Leases[key]; ok && lease == 0 {
		lease = l.LeaseMS
	}
	if l, ok := m.st.Leases[key]; !ok || epoch > l.Epoch {
		m.st.Leases[key] = leaseState{Holder: holder, Epoch: epoch, LeaseMS: lease, At: at}
	}
	a := map[string]string{
		AttrCoordScope: scope, AttrCoordScopeID: id, AttrCoordHolder: holder, AttrCoordEpoch: u64(epoch),
		AttrCoordBeat: seq, AttrWorkspace: ws,
	}
	if lease > 0 {
		a[AttrCoordLeaseMS] = u64(lease)
	}
	if inferred {
		a[AttrCoordInferred] = "true"
	}
	m.out(EventCoordHeartbeat, "", "", at, a)
}

// beatSeq is the contract's beat number, unique per scope. Ligus counts
// beats per holder process (the count restarts with the process), so the
// epoch is part of it: "e<epoch>.<beat>".
func beatSeq(epoch, beat uint64) string { return "e" + u64(epoch) + "." + u64(beat) }

func (m *Mapper) seenBeat(key, beat string) bool {
	for _, b := range m.st.Beats[key] {
		if b == beat {
			return true
		}
	}
	return false
}
