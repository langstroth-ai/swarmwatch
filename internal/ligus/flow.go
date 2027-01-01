package ligus

import (
	"strconv"
	"strings"
)

// Flow measurements recorded by the device that ran the turn: workspace
// touches (opaque file and repo keys), measured progress, edge waits and
// route stops. Ids, enums, numbers and opaque keys only.

var (
	progressKinds = set("tests_passing", "diff_converged", "files_written")
	stopReasons   = set("rate_limited", "window_exhausted", "provider_down", "refusal", "unreachable", "timeout")
)

// flowAgent is the run a measurement about a turn belongs to: the turn's
// own agent when the turn is known, else the fact's agent key.
func (m *Mapper) flowAgent(f Fact) string {
	if t, ok := m.st.Turns[uuidAttr(f, "ligus.turn.id")]; ok {
		return t.Row.AgentID
	}
	return m.agentOf(f)
}

// agentLabel names a pseudonymised agent key the way turns name their
// agent: AgentLabel of an agent id, "primary" for the primary runtime,
// else the key made opaque.
func (m *Mapper) agentLabel(key string) string {
	switch {
	case key == "" || key == PrimaryAgent:
		return PrimaryAgent
	case IsUUID(key):
		return AgentLabel(key)
	}
	return m.ident(key)
}

func (m *Mapper) flow(f Fact) {
	at := f.At()
	ws := m.ws(f)
	chat := uuidAttr(f, "ligus.chat.id")
	switch f.Kind {
	case FactTouch:
		key := opaqueKey(f.str("ligus.file.key"))
		if key == "" {
			return
		}
		a := map[string]string{AttrFileKey: key, AttrWorkspace: ws}
		if k := opaqueKey(f.str("ligus.repo.key")); k != "" {
			a[AttrRepoKey] = k
		}
		if k := oneOf(f.str("ligus.touch.kind"), set("edit", "create", "delete"), ""); k != "" {
			a[AttrTouchKind] = k
		}
		if p := uuidAttr(f, "ligus.proposal.id"); p != "" {
			a[AttrProposalID] = p
		}
		m.out(EventTouch, chat, m.flowAgent(f), at, a)
	case FactProgress:
		units := f.num("ligus.progress.units")
		if units <= 0 {
			return
		}
		a := map[string]string{AttrProgressUnits: strconv.FormatFloat(units, 'f', -1, 64), AttrWorkspace: ws}
		if k := oneOf(f.str("ligus.progress.kind"), progressKinds, ""); k != "" {
			a[AttrProgressKind] = k
		}
		m.out(EventProgress, chat, m.flowAgent(f), at, a)
	case FactEdgeWait:
		a := map[string]string{
			"ligus.flow.edge":    oneOf(f.str("ligus.edge"), set("gate", "stage", "handoff"), "other"),
			"ligus.flow.wait_ms": i64(f.int("ligus.edge.wait_ms")), AttrChatID: chat, AttrWorkspace: ws,
		}
		if ref := m.ident(f.str("ligus.edge.reference")); ref != "" {
			a["ligus.flow.reference"] = ref
		}
		if h := m.pid(f.str("ligus.host.id_hash")); h != "" {
			a[AttrHostID] = h
		}
		m.out(EventEdgeWait, "", "", at, a)
	case FactRouteStop:
		route := f.str("ligus.route.key")
		if !strings.HasPrefix(route, "runtime:") {
			route = m.agentKey(route) // a runtime route names a runtime, not an agent
		}
		a := map[string]string{
			"ligus.route.route":    m.agentLabel(route),
			"ligus.route.reason":   oneOf(snake(f.str("ligus.route.stop_reason")), stopReasons, "other"),
			"ligus.route.failures": i64(f.int("ligus.route.failures")), AttrWorkspace: ws,
		}
		if u := f.int("ligus.route.until_ms"); u > 0 {
			a["ligus.route.until_ms"] = i64(u)
		}
		if h := m.pid(f.str("ligus.host.id_hash")); h != "" {
			a[AttrHostID] = h
		}
		m.out(EventRouteStop, "", "", at, a)
	}
}
