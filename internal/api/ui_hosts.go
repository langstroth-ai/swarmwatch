package api

// Hosts (DESIGN.md §9, PLAN.md WS4):
//
//	GET /api/v1/hosts?at=   every machine seen: liveness from heartbeats, the
//	                        machines runs and turns came from (host.name), the
//	                        work on each, its recent runs, the inference
//	                        endpoints and the gateways on it
//
// Read-only; computed from heartbeats, runs, turns, stalls and the scrape
// targets.

import (
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// EndpointInfo is one scraped inference endpoint as configured: its name,
// the machine it runs on and the other names model calls may use for it.
type EndpointInfo struct {
	Name string `json:"name"`
	// Host is the machine: the target's "host" setting, else the host in
	// its URL (the server's own name for a loopback URL). Empty if unknown.
	Host string `json:"host,omitempty"`
	// Aliases are other names for the endpoint: the URL's host:port and
	// host, and the target's "aliases" (e.g. a gateway's worker name).
	Aliases []string `json:"aliases,omitempty"`
}

// EndpointCatalog describes scrape targets for the Hosts page and the
// inference calls view. self is this server's machine name, used for
// loopback URLs (an endpoint on the same machine as swarmwatch).
func EndpointCatalog(targets []scrape.Target, self string) []EndpointInfo {
	out := make([]EndpointInfo, 0, len(targets))
	for _, t := range targets {
		e := EndpointInfo{Name: t.Name, Host: t.Host}
		if u, err := url.Parse(t.URL); err == nil && u.Host != "" {
			h := u.Hostname()
			e.Aliases = append(e.Aliases, u.Host)
			if h != u.Host {
				e.Aliases = append(e.Aliases, h)
			}
			if e.Host == "" {
				if isLoopback(h) {
					e.Host = self
				} else {
					e.Host = h
				}
			}
		}
		e.Aliases = append(e.Aliases, t.Aliases...)
		out = append(out, e)
	}
	return out
}

func isLoopback(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// endpointCatalog is the scrape targets plus the endpoints the cost
// config places on a host (hosts[].endpoints) that no target places.
func (s *Server) endpointCatalog() []EndpointInfo {
	out := append([]EndpointInfo(nil), s.Endpoints...)
	if s.Cost == nil || s.Cost.Config == nil {
		return out
	}
	placed := map[string]int{}
	for i, e := range out {
		placed[e.Name] = i
	}
	for _, h := range s.Cost.Config.Hosts {
		for _, name := range h.Endpoints {
			if i, ok := placed[name]; ok {
				if out[i].Host == "" {
					out[i].Host = h.Name
				}
				continue
			}
			placed[name] = len(out)
			out = append(out, EndpointInfo{Name: name, Host: h.Name})
		}
	}
	return out
}

// HostRun is one recent run on a host.
type HostRun struct {
	ID      string          `json:"id"`
	RootID  string          `json:"root_id"`
	Agent   string          `json:"agent"`
	Runtime string          `json:"runtime"`
	Status  model.RunStatus `json:"status"`
	Start   time.Time       `json:"start"`
}

// HostView is one host.
type HostView struct {
	// Host is the machine's name: host.name when records carry it, else
	// its host id. It is the row's key.
	Host string `json:"host"`
	// HostID is the liveness id heartbeats use; equal to Host when the
	// host is only known by one name.
	HostID    string    `json:"host_id"`
	Kind      string    `json:"kind,omitempty"` // Ligus: device | worker
	Online    bool      `json:"online"`
	Known     bool      `json:"known"` // heartbeats seen; false = only named by runs and turns
	LastSeen  time.Time `json:"last_seen,omitzero"`
	OfflineAt time.Time `json:"offline_at,omitzero"`
	// LastRun is the start of the latest run seen on the host.
	LastRun   time.Time `json:"last_run,omitzero"`
	Agents    []string  `json:"agents"`
	Turns24h  int       `json:"turns_24h"`
	OpenTurns int       `json:"open_turns"`
	Stalled   int       `json:"stalled"` // runs or turns stranded because the host is offline
	// Runs are the latest runs on the host (at most MaxHostRuns), newest
	// first; RunCount counts every run seen in the lookback.
	Runs     []HostRun `json:"runs"`
	RunCount int       `json:"run_count"`
	// Endpoints are the scraped inference endpoints on this machine.
	Endpoints []string `json:"endpoints"`
	// Gateways are the inference gateways or proxies on this machine that
	// reported calls in the last 24 h (service.name of the call spans).
	Gateways []string `json:"gateways"`
	// Source is how the row's name was decided from its runs and turns
	// (model.HostSource*: alias, else sender, else token); empty when only
	// heartbeats or config name the machine. Display only.
	Source string `json:"source,omitempty"`
	// Aliases are the machine's other names: configured aliases and the
	// names records used that were folded into this row.
	Aliases []string `json:"aliases,omitempty"`
}

// MaxHostRuns caps HostView.Runs.
const MaxHostRuns = 5

// hostRunLookback is how far back runs name hosts for the Hosts page.
const hostRunLookback = 7 * 24 * time.Hour

// HostsInput is what BuildHosts reads.
type HostsInput struct {
	Now       time.Time
	Live      []model.HostLiveness
	Ligus     []store.LigusHost
	Turns     []model.Turn // last 24 h
	Open      []model.Turn // open turns
	Stalls    []model.Stall
	Runs      []model.Run // recent runs, any order
	Endpoints []EndpointInfo
	Calls     []InferenceCall // gateway calls in the last 24 h
	// Hosts maps a machine's other names to one display name (aliases);
	// nil is none.
	Hosts *hostattr.Config
}

// hostKey compares machine names: case-insensitive, and a short name
// matches its fully qualified form (box matches box.local, box.tailnet.ts.net).
func hostKey(h string) string { return hostattr.Key(h) }

// sourceRank orders host-name sources for a row's label: an alias the
// operator configured first, then the sender's own name, then the token.
var sourceRank = map[string]int{model.HostSourceAlias: 3, model.HostSourceSender: 2, model.HostSourceToken: 1}

func turnHost(t model.Turn) string { return firstNonEmpty(t.Host, t.HostID) }

// turnSource is how a turn's host name was decided; a name from the host
// id alone came from the sender too.
func turnSource(t model.Turn) string { return firstNonEmpty(t.HostSource, model.HostSourceSender) }

// BuildHosts merges liveness, Ligus host rows, runs, turns, stalls and the
// scrape targets into one row per machine. A heartbeat id that turns also
// name together with a host.name is folded into that name's row. Pure.
func BuildHosts(in HostsInput) []HostView {
	timeout := rungraph.DefaultStallPolicy().HostTimeout
	// Liveness ids that records pair with a machine name.
	nameOf := map[string]string{}
	for _, ts := range [][]model.Turn{in.Turns, in.Open} {
		for _, t := range ts {
			if t.HostID != "" && t.Host != "" && t.Host != t.HostID {
				nameOf[t.HostID] = t.Host
			}
		}
	}
	by := map[string]*HostView{}
	agents := map[string]map[string]bool{}
	seen := map[string]map[string]bool{} // row key -> names records used
	named := func(name, src string) *HostView {
		if n, ok := nameOf[name]; ok {
			name = n
		}
		raw := name
		if d, ok := in.Hosts.Display(name); ok {
			name, src = d, model.HostSourceAlias
		}
		k := hostKey(name)
		h, ok := by[k]
		if !ok {
			h = &HostView{Host: name, HostID: name, Agents: []string{}, Runs: []HostRun{}, Endpoints: []string{}, Gateways: []string{}}
			by[k] = h
			agents[k] = map[string]bool{}
			seen[k] = map[string]bool{}
		}
		seen[k][raw] = true
		if sourceRank[src] > sourceRank[h.Source] {
			h.Source = src
		}
		return h
	}
	get := func(name string) *HostView { return named(name, "") }
	for _, l := range in.Live {
		if l.HostID == "" {
			continue
		}
		h := get(l.HostID)
		h.HostID = l.HostID
		h.Known, h.LastSeen, h.OfflineAt = true, l.LastSeen, l.OfflineAt
		h.Online = !hostOffline(l, in.Now, timeout)
	}
	for _, l := range in.Ligus {
		if l.Removed {
			continue
		}
		get(l.ID).Kind = l.Kind
	}
	for _, t := range in.Turns {
		name := turnHost(t)
		if name == "" {
			continue
		}
		h := named(name, turnSource(t))
		h.Turns24h++
		agents[hostKey(h.Host)][agentKey(t)] = true
	}
	for _, t := range in.Open {
		if name := turnHost(t); name != "" {
			get(name).OpenTurns++
		}
	}
	for _, s := range in.Stalls {
		if s.Reason == model.StallHostOffline && s.HostID != "" {
			get(s.HostID).Stalled++
		}
	}
	runs := append([]model.Run(nil), in.Runs...)
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].Start.After(runs[j].Start) })
	for _, r := range runs {
		if r.Host == "" || store.IsTestRuntime(r.Runtime) {
			continue
		}
		h := named(r.Host, firstNonEmpty(r.HostSource, model.HostSourceSender))
		h.RunCount++
		if r.Start.After(h.LastRun) {
			h.LastRun = r.Start
		}
		if len(h.Runs) < MaxHostRuns {
			h.Runs = append(h.Runs, HostRun{ID: r.ID, RootID: firstNonEmpty(r.RootID, r.ID), Agent: agentLabel(r.AgentName, r.Runtime),
				Runtime: r.Runtime, Status: r.Status, Start: r.Start})
		}
	}
	for _, e := range in.Endpoints {
		if e.Host == "" {
			continue
		}
		h := get(e.Host)
		h.Endpoints = append(h.Endpoints, e.Name)
	}
	gw := map[string]map[string]bool{}
	for _, c := range in.Calls {
		if c.GatewayHost == "" {
			continue
		}
		h := get(c.GatewayHost)
		k := hostKey(h.Host)
		if gw[k] == nil {
			gw[k] = map[string]bool{}
		}
		gw[k][c.Gateway] = true
	}
	for k, m := range gw {
		by[k].Gateways = keys(m)
	}
	out := make([]HostView, 0, len(by))
	for k, h := range by {
		for a := range agents[k] {
			h.Agents = append(h.Agents, a)
		}
		names := map[string]bool{}
		for n := range seen[k] {
			names[n] = true
		}
		for _, a := range in.Hosts.AliasesOf(h.Host) {
			names[a] = true
		}
		delete(names, h.Host)
		delete(names, h.HostID)
		h.Aliases = keys(names)
		sort.Strings(h.Agents)
		sort.Strings(h.Endpoints)
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if off(a) != off(b) {
			return off(a) // offline first
		}
		return a.Host < b.Host
	})
	return out
}

// off reports a host known (heartbeats) to be offline.
func off(h HostView) bool { return h.Known && !h.Online }

func (s *Server) hosts(w http.ResponseWriter, r *http.Request) {
	now, err := asOf(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	in := HostsInput{Now: now, Endpoints: s.endpointCatalog(), Hosts: s.Hosts}
	ow, err := s.Store.OpenWork(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	in.Live, in.Open = ow.Hosts, ow.Turns
	if in.Turns, err = s.Store.Turns(ctx, store.TurnFilter{Since: now.Add(-24 * time.Hour), Until: now, Limit: 10000}); err != nil {
		s.fail(w, err)
		return
	}
	if in.Stalls, err = s.Store.Stalls(ctx, store.StallFilter{}); err != nil {
		s.fail(w, err)
		return
	}
	rs, err := s.Store.ListRuns(ctx, store.RunFilter{Since: now.Add(-hostRunLookback), HideTests: true, Limit: 1000})
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, x := range rs {
		if !x.Start.After(now) {
			in.Runs = append(in.Runs, x.Run)
		}
	}
	if in.Calls, err = s.inferenceCalls(ctx, store.InferenceCallFilter{Since: now.Add(-24 * time.Hour), Until: now}); err != nil {
		s.fail(w, err)
		return
	}
	if ls, ok := s.Store.(store.LigusStore); ok {
		if in.Ligus, err = ls.LigusHosts(ctx, ""); err != nil {
			s.fail(w, err)
			return
		}
	}
	writeJSON(w, map[string]any{"at": now, "hosts": BuildHosts(in)})
}
