package ligus

import (
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Roster, hosts and leases. `agent` and `host` state facts come from the
// workspace config log; every line of one observation shares its seq, so
// an agent or host missing from a newer observation of its workspace was
// removed (EndRead). Agents are named by AgentLabel, never their display
// name; device and host ids arrive hashed by Ligus and are pseudonymised
// again here.

func (m *Mapper) agent(f Fact) {
	ws := m.ws(f)
	id := m.agentOf(f)
	if ws == "" || !IsUUID(id) {
		return
	}
	if f.Seq > m.st.AgentSeq[ws] {
		m.st.AgentSeq[ws] = f.Seq
	}
	m.rosterSeen[ws] = true
	row := store.LigusAgent{
		ID: id, WorkspaceID: ws, Name: AgentLabel(id), RuntimeID: m.ident(f.str("ligus.runtime.id")),
		HostID: m.pid(f.str("ligus.host.id_hash")),
	}
	k := ws + "|" + id
	a, ok := m.st.Agents[k]
	if !ok {
		a = &agentState{}
		m.st.Agents[k] = a
	}
	if f.Seq > a.Seq {
		a.Seq = f.Seq
	}
	if !ok || a.Row != row {
		a.Row = row
		m.upd.agents[k] = row
	}
}

func (m *Mapper) host(f Fact) {
	ws := m.ws(f)
	id := m.pid(f.str("ligus.host.id_hash"))
	if ws == "" || id == "" {
		return
	}
	if f.Seq > m.st.HostSeq[ws] {
		m.st.HostSeq[ws] = f.Seq
	}
	m.hostsSeen[ws] = true
	row := store.LigusHost{
		ID: id, WorkspaceID: ws, Kind: oneOf(f.str("ligus.host.kind"), set("device", "worker"), "device"),
		LastSeen: f.ms("ligus.host.last_seen_ms"),
	}
	k := ws + "|" + id
	h, ok := m.st.Hosts[k]
	if !ok {
		h = &hostState{}
		m.st.Hosts[k] = h
	}
	if f.Seq > h.Seq {
		h.Seq = f.Seq
	}
	if !ok || h.Row != row {
		h.Row = row
		m.upd.hosts[k] = row
	}
}

// lease maps a coordinator lease as the fold holds it: a newer epoch is a
// claim, reported as a heartbeat (beat "e<epoch>.claim") so every member
// device sees the holder, epoch and lease length; the holder's renewals
// arrive as guard signals. A lease that becomes released is reported once.
func (m *Mapper) lease(f Fact) {
	scope := leaseScope(f.str("ligus.lease.scope"))
	sid := m.scopeID(scope, f.str("ligus.lease.scope_id_hash"), f.str("ligus.lease.scope_id"))
	epoch, leaseMS := uint64(f.int("ligus.lease.epoch")), uint64(f.int("ligus.lease.lease_ms"))
	if scope == "" || sid == "" || epoch == 0 || leaseMS == 0 {
		return // Ligus fences these as invalid
	}
	ws := m.ws(f)
	holder := m.pid(f.str("ligus.lease.holder_hash"))
	at := f.ms("ligus.lease.claimed_at_ms")
	if at.IsZero() {
		at = f.At()
	}
	key := scope + "|" + sid
	cur, ok := m.st.Leases[key]
	if !ok || epoch > cur.Epoch {
		m.out(EventCoordHeartbeat, "", "", at, map[string]string{
			AttrCoordScope: scope, AttrCoordScopeID: sid, AttrCoordHolder: holder, AttrCoordLeaseMS: u64(leaseMS),
			AttrCoordEpoch: u64(epoch), AttrCoordBeat: "e" + u64(epoch) + ".claim",
			"ligus.coordinator.claim_reason": oneOf(f.str("ligus.lease.reason"), set("initial", "lapsed", "handover", "released"), "other"),
			AttrWorkspace:                    ws,
		})
		cur = leaseState{Holder: holder, Epoch: epoch, LeaseMS: leaseMS, At: at}
	} else if epoch < cur.Epoch {
		return // an older observation
	}
	released := f.flag("ligus.lease.released")
	if released && !cur.Released {
		m.out(EventLeaseReleased, "", "", f.At(), map[string]string{
			AttrCoordScope: scope, AttrCoordScopeID: sid, AttrCoordHolder: holder, AttrCoordEpoch: u64(epoch), AttrWorkspace: ws,
		})
	}
	cur.Released = released
	m.st.Leases[key] = cur
}
