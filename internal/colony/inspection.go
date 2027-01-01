package colony

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// The inspection view (bee-inspired-design §16): a beekeeper's checklist of
// vital signs in a fixed order, each answerable at a glance, green / amber
// / red with a one-line reason and a link to the deep view. This file
// serves the tiles' data (the UI draws them) and the inspection log.
//
//	queenright   coordinator leases fresh, or a turn completed recently
//	brood        outcome mix of recent turns per agent: spotty (platform) vs a solid failing column (one agent)
//	stores       plan windows and budget forecast to last until they refill
//	space        hand-off queues (tremble), tight headroom
//	swarm_cells  pre-split signals: broadcast reach (dilution), occupancy past the nuc
//	pests        guard false rejects, drift, hygiene detections
//	temperament  revise loops and rejections on proposals
//	entrance     turns per hour by agent (sparkline) and hosts online

// Tile statuses.
const (
	Green = "green"
	Amber = "amber"
	Red   = "red"
)

// Tile is one vital sign.
type Tile struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason"`
	Link   string `json:"link"` // the deep view's API path
	Data   any    `json:"data,omitempty"`
}

// BroodCell is one agent's column of recent outcomes.
type BroodCell struct {
	Agent    string         `json:"agent"`
	Outcomes map[string]int `json:"outcomes"`
	Turns    int            `json:"turns"`
	Failed   int            `json:"failed"`
}

// Entrance is the traffic tile's data.
type Entrance struct {
	Hourly      map[string][]int `json:"hourly"` // agent → turns per hour, oldest first
	HostsOnline int              `json:"hosts_online"`
}

// InspectionReport is the whole view.
type InspectionReport struct {
	Now   time.Time `json:"now"`
	Tiles []Tile    `json:"tiles"`
	// Last and Changes compare with the last logged inspection: tiles whose status
	// changed (nil when there is none).
	Last    *store.Inspection `json:"last_inspection,omitempty"`
	Changes []TileChange      `json:"changes,omitempty"`
}

// TileChange is a tile whose status changed since the last inspection.
type TileChange struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

func worst(a, b string) string {
	rank := map[string]int{Green: 0, Amber: 1, Red: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// BroodPattern classifies the outcome mix of recent turns. A solid
// column: one agent with at least minTurns turns failing at least half of
// them (an agent problem). Spotty: failures spread over two or more agents
// with an overall failure rate of at least 20% (a platform problem). Pure.
func BroodPattern(turns []model.Turn, minTurns int) (string, string, []BroodCell) {
	by := map[string]*BroodCell{}
	total, failed := 0, 0
	for _, t := range turns {
		succ, ok := turnSuccess(t.Outcome)
		if !ok || t.Open {
			continue
		}
		a := firstNonEmpty(t.AgentName, t.RunID)
		c := by[a]
		if c == nil {
			c = &BroodCell{Agent: a, Outcomes: map[string]int{}}
			by[a] = c
		}
		c.Outcomes[string(t.Outcome)]++
		c.Turns++
		total++
		if succ < 1 {
			c.Failed++
			failed++
		}
	}
	cells := make([]BroodCell, 0, len(by))
	var solid []string
	failing := 0
	for _, k := range sortedKeys(by) {
		c := by[k]
		cells = append(cells, *c)
		if c.Failed > 0 {
			failing++
		}
		if c.Turns >= minTurns && 2*c.Failed >= c.Turns {
			solid = append(solid, c.Agent)
		}
	}
	switch {
	case total == 0:
		return Amber, "no completed turns to judge", cells
	case len(solid) > 0:
		return Red, "solid column of failures: " + strings.Join(solid, ", ") + " (an agent problem)", cells
	case failing >= 2 && 5*failed >= total:
		return Red, fmt.Sprintf("spotty brood: %d of %d turns failed across %d agents (a platform problem)", failed, total, failing), cells
	case failed > 0:
		return Green, fmt.Sprintf("%d of %d turns failed, scattered", failed, total), cells
	}
	return Green, fmt.Sprintf("%d turns, no failures", total), cells
}

// Inspection builds the eight tiles at now.
func (s *Service) Inspection(ctx context.Context, now time.Time, _ time.Duration) (InspectionReport, error) {
	rep := InspectionReport{Now: now}
	var tiles []Tile
	add := func(t Tile, err error) error {
		if err != nil {
			return err
		}
		tiles = append(tiles, t)
		return nil
	}
	for _, f := range []func(context.Context, time.Time) (Tile, error){
		s.tileQueenright, s.tileBrood, s.tileStores, s.tileSpace, s.tileSwarmCells, s.tilePests, s.tileTemperament, s.tileEntrance,
	} {
		if err := add(f(ctx, now)); err != nil {
			return rep, err
		}
	}
	rep.Tiles = tiles
	last, err := s.Store.Inspections(ctx, 1)
	if err != nil {
		return rep, err
	}
	if len(last) == 1 {
		rep.Last = &last[0]
		rep.Changes = CompareTiles(last[0].Tiles, tiles)
	}
	return rep, nil
}

// CompareTiles lists tiles whose status changed. Pure.
func CompareTiles(prev []store.TileRecord, cur []Tile) []TileChange {
	was := map[string]string{}
	for _, t := range prev {
		was[t.Name] = t.Status
	}
	out := []TileChange{}
	for _, t := range cur {
		if w, ok := was[t.Name]; ok && w != t.Status {
			out = append(out, TileChange{Name: t.Name, From: w, To: t.Status})
		}
	}
	return out
}

// RecordInspection snapshots the tiles (status and reason) with a note.
func (s *Service) RecordInspection(ctx context.Context, note string, now time.Time) (store.Inspection, error) {
	rep, err := s.Inspection(ctx, now, 0)
	if err != nil {
		return store.Inspection{}, err
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	in := store.Inspection{ID: "insp_" + hex.EncodeToString(b), At: now, Note: strings.TrimSpace(note)}
	if len(in.Note) > 2000 {
		in.Note = in.Note[:2000]
	}
	for _, t := range rep.Tiles {
		in.Tiles = append(in.Tiles, store.TileRecord{Name: t.Name, Status: t.Status, Reason: t.Reason})
	}
	return in, s.Store.RecordInspection(ctx, in)
}

// InspectionLog lists logged inspections, newest first.
func (s *Service) InspectionLog(ctx context.Context, _ time.Time, _ time.Duration) (map[string]any, error) {
	ins, err := s.Store.Inspections(ctx, 100)
	if ins == nil {
		ins = []store.Inspection{}
	}
	return map[string]any{"inspections": ins}, err
}

func (s *Service) tileQueenright(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "queenright", Status: Green, Link: "/api/v1/colony/queenright"}
	q, err := s.Queenright(ctx, now, 0)
	if err != nil {
		return t, err
	}
	t.Data = q.Coordinators
	var lapsed, split, quiet, ok []string
	for _, c := range q.Coordinators {
		id := c.Scope + " " + c.ScopeID
		switch {
		case c.SplitBrain:
			split = append(split, id)
		case c.Status == QueenLapsed:
			lapsed = append(lapsed, id)
		case c.Status == QueenQuiet:
			quiet = append(quiet, id)
		default:
			ok = append(ok, id)
		}
	}
	switch {
	case len(split) > 0:
		t.Status, t.Reason = Red, "split brain: "+strings.Join(split, ", ")
	case len(lapsed) > 0:
		t.Status, t.Reason = Red, "coordinator lease lapsed: "+strings.Join(lapsed, ", ")
	case len(ok) == 0:
		t.Status, t.Reason = Amber, "no coordinator heartbeat and no turn completed recently"
	case len(quiet) > 0:
		t.Status, t.Reason = Amber, fmt.Sprintf("%d scope(s) queenright, %d quiet", len(ok), len(quiet))
	default:
		t.Reason = fmt.Sprintf("%d scope(s) queenright", len(ok))
	}
	return t, nil
}

func (s *Service) tileBrood(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "brood", Link: "/api/v1/turns"}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: now.Add(-24 * time.Hour), Until: now, Limit: 10000})
	if err != nil {
		return t, err
	}
	var cells []BroodCell
	t.Status, t.Reason, cells = BroodPattern(turns, 5)
	t.Data = cells
	return t, nil
}

func (s *Service) tileStores(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "stores", Status: Green, Reason: "everything lasts until it refills", Link: "/api/v1/colony/stores"}
	st, err := s.Stores(ctx, now, 0)
	if err != nil {
		return t, err
	}
	t.Data = st.Stores
	for _, x := range st.Stores {
		if !x.BeforeReset {
			continue
		}
		sev := Amber
		if x.Kind == "monthly_budget" || x.HoursLeft < 1 {
			sev = Red
		}
		t.Status = worst(t.Status, sev)
		t.Reason = fmt.Sprintf("%s runs out in %.1fh, before it refills", x.Name, max(x.HoursLeft, 0))
	}
	if len(st.Stores) == 0 {
		t.Reason = "no plan windows or budget tracked"
	}
	return t, nil
}

func (s *Service) tileSpace(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "space", Status: Green, Reason: "no hand-off queues", Link: "/api/v1/colony/tremble"}
	tr, err := s.Tremble(ctx, now, time.Hour)
	if err != nil {
		return t, err
	}
	sl, err := s.Slack(ctx, now, 0)
	if err != nil {
		return t, err
	}
	t.Data = map[string]any{"stations": tr.Stations, "slack": sl.Gauge}
	sort.Slice(tr.Stations, func(i, j int) bool { return tr.Stations[i].Queued > tr.Stations[j].Queued })
	for _, st := range tr.Stations {
		switch {
		case st.Tremble >= 0.5 && st.Queued >= 3:
			t.Status, t.Reason = Red, BottleneckSummary(st)
		case st.Queued > 0 && t.Status == Green:
			t.Status, t.Reason = Amber, fmt.Sprintf("%d waiting at %s %s (median %s)", st.Queued, st.Kind, st.Name,
				time.Duration(st.MedianWaitMS)*time.Millisecond)
		}
	}
	for _, g := range sl.Gauge {
		if g.Status == SlackTight && t.Status == Green {
			t.Status, t.Reason = Amber, fmt.Sprintf("%s %s headroom %.0f%%: tight", g.Kind, g.Name, 100*g.Headroom)
		}
	}
	return t, nil
}

func (s *Service) tileSwarmCells(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "swarm_cells", Status: Green, Reason: "no pre-split signals", Link: "/api/v1/colony/nuc"}
	q, err := s.Queenright(ctx, now, 0)
	if err != nil {
		return t, err
	}
	o, err := s.Nuc(ctx, now, 0)
	if err != nil {
		return t, err
	}
	t.Data = map[string]any{"occupancy": o}
	for _, c := range q.Coordinators {
		if c.Reach >= 0 && c.Reach < 0.8 {
			t.Status, t.Reason = Amber, fmt.Sprintf("%s %s broadcast reached %.0f%% of %d members: diluted", c.Scope, c.ScopeID,
				100*c.Reach, c.Members)
		}
	}
	if o.Suggest != TierNuc && t.Status == Green {
		t.Status, t.Reason = Amber, "outgrowing the "+TierNuc+": "+strings.Join(o.Reasons, ", ")
	}
	return t, nil
}

func (s *Service) tilePests(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "pests", Status: Green, Reason: "no guard, drift or hygiene findings", Link: "/api/v1/colony/guard"}
	g, err := s.Guard(ctx, now, 24*time.Hour, 0)
	if err != nil {
		return t, err
	}
	d, err := s.Drift(ctx, now, 0)
	if err != nil {
		return t, err
	}
	h, err := s.Hygiene(ctx, now, 24*time.Hour)
	if err != nil {
		return t, err
	}
	t.Data = map[string]any{"guard_false_reject_rate": g.FalseRejectRate, "drift": d.Items, "hygiene": h.Rows}
	for _, it := range d.Items {
		if it.Kind == DriftUnboundHost {
			t.Status, t.Reason = Red, fmt.Sprintf("host %s serving workspace %s it is not registered in", it.Host, it.Workspace)
		}
	}
	if t.Status == Green && g.FalseRejectRate >= 0.2 {
		t.Status, t.Reason = Amber, fmt.Sprintf("guards refused %.0f%% of nestmates today", 100*g.FalseRejectRate)
	}
	for _, r := range h.Rows {
		if n := r.Counts["injection_detected"] + r.Counts["secret_in_diff"]; n > 0 && t.Status == Green {
			t.Status, t.Reason = Amber, fmt.Sprintf("%d injection or secret detection(s) in %s today", n, r.Workspace)
		}
	}
	if t.Status == Green && len(d.Items) > 0 {
		t.Status, t.Reason = Amber, fmt.Sprintf("%d agent(s) in new territory", len(d.Items))
	}
	return t, nil
}

func (s *Service) tileTemperament(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "temperament", Status: Green, Link: "/api/v1/colony/decisions"}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{Since: now.Add(-7 * 24 * time.Hour)})
	if err != nil {
		return t, err
	}
	n, revised, rejected := 0, 0, 0
	for _, p := range props {
		n++
		if p.Revises > 0 {
			revised++
		}
		if p.Status == "rejected" {
			rejected++
		}
	}
	t.Data = map[string]int{"proposals": n, "revised": revised, "rejected": rejected}
	switch {
	case n == 0:
		t.Reason = "no proposals this week"
	case 2*(revised+rejected) > n:
		t.Status, t.Reason = Amber, fmt.Sprintf("friction: %d of %d proposals revised, %d rejected this week", revised, n, rejected)
	default:
		t.Reason = fmt.Sprintf("%d proposals this week, %d revised, %d rejected", n, revised, rejected)
	}
	return t, nil
}

func (s *Service) tileEntrance(ctx context.Context, now time.Time) (Tile, error) {
	t := Tile{Name: "entrance", Status: Green, Link: "/api/v1/runs?roots=1"}
	turns, err := s.Store.Turns(ctx, store.TurnFilter{Since: now.Add(-24 * time.Hour), Until: now, Limit: 10000})
	if err != nil {
		return t, err
	}
	e := Entrance{Hourly: map[string][]int{}}
	lastHour := 0
	for _, tr := range turns {
		a := firstNonEmpty(tr.AgentName, tr.RunID)
		if e.Hourly[a] == nil {
			e.Hourly[a] = make([]int, 24)
		}
		i := 23 - int(now.Sub(tr.Start)/time.Hour)
		if i >= 0 && i < 24 {
			e.Hourly[a][i]++
			if i == 23 {
				lastHour++
			}
		}
	}
	ow, err := s.Store.OpenWork(ctx)
	if err != nil {
		return t, err
	}
	for _, h := range ow.Hosts {
		if now.Sub(h.LastSeen) <= 10*time.Minute && (h.OfflineAt.IsZero() || h.OfflineAt.Before(h.LastSeen)) {
			e.HostsOnline++
		}
	}
	t.Data = e
	switch {
	case lastHour > 0:
		t.Reason = fmt.Sprintf("%d turns in the last hour, %d hosts online", lastHour, e.HostsOnline)
	case len(turns) > 0:
		t.Status, t.Reason = Amber, "quiet: no turns in the last hour"
	default:
		t.Status, t.Reason = Amber, "no traffic in 24h"
	}
	return t, nil
}
