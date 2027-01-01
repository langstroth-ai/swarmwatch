package api

// The inspection home page (docs/brand/bee-inspired-design.md §16, §22 E3):
//
//	GET /api/v1/inspection?at=&window=24h
//
// Eight tiles in a fixed order, each answering one "is the colony OK?"
// question at a glance with a status, a one-line reason and a link to the
// deep view. Tiles whose data no source provides say so (status unknown)
// rather than guess. Computed server-side from the store; read-only.

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/ligus"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// TileStatus is a tile's verdict. Unknown means no source covers it (or too
// little data to judge); it never counts as healthy or unhealthy.
type TileStatus string

// Tile statuses, best to worst.
const (
	TileOK      TileStatus = "ok"
	TileWarn    TileStatus = "warn"
	TileBad     TileStatus = "bad"
	TileUnknown TileStatus = "unknown"
)

func (t TileStatus) rank() int {
	switch t {
	case TileOK:
		return 1
	case TileWarn:
		return 2
	case TileBad:
		return 3
	}
	return 0
}

// TileFact is one labelled reading on a tile.
type TileFact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// OutcomeRow is one agent's recent outcomes, oldest first, for the brood
// grid; Cells holds outcome strings ("open" for in-flight turns).
type OutcomeRow struct {
	Agent  string   `json:"agent"`
	Cells  []string `json:"cells"`
	Failed int      `json:"failed"`
	Total  int      `json:"total"`
}

// Tile is one inspection check.
type Tile struct {
	Key      string     `json:"key"`
	Title    string     `json:"title"`    // what the tile measures, a short noun phrase (the heading)
	Check    string     `json:"check"`    // the beekeeper's check it maps to
	Question string     `json:"question"` // the plain question it answers
	Status   TileStatus `json:"status"`
	Reason   string     `json:"reason"`
	Link     string     `json:"link"` // UI route of the deep view
	Facts    []TileFact `json:"facts"`
	// Series is a sparkline (entrance: turns per hour, oldest first).
	Series []int `json:"series,omitempty"`
	// Grid is the brood pattern: outcome cells per agent.
	Grid []OutcomeRow `json:"grid,omitempty"`
	// Badge, when set, replaces the status label in the UI ("Idle" for
	// open work that has gone quiet: unknown, not a failure).
	Badge string `json:"badge,omitempty"`
	// Enable says how to light up a tile that has no data to judge: a
	// short line and one command to copy.
	Enable *Enable `json:"enable,omitempty"`
}

// Enable is a "how to turn this on" hint for a tile or view without data.
type Enable struct {
	Text    string `json:"text"`
	Command string `json:"command"`
}

// Inspection is the /inspection response.
type Inspection struct {
	At     time.Time  `json:"at"`
	Window string     `json:"window"`
	Status TileStatus `json:"status"` // worst known tile
	Tiles  []Tile     `json:"tiles"`
}

// InspectionInput is everything the tiles read. Optional sources are nil or
// flagged absent; Inspect is pure.
type InspectionInput struct {
	Now    time.Time
	Window time.Duration

	Turns     []model.Turn // started within the window (any state)
	Traffic   []model.Turn // started within the last 24 h (entrance)
	OpenTurns []model.Turn // every open turn
	LastDone  time.Time    // latest completed turn end, any age (zero = none)
	Stalls    []model.Stall
	Hosts     []model.HostLiveness
	Runs      []model.Run  // runs of trees active in the last 14 days
	Edges     []model.Edge // edges of trees active in the window (hand-off waits)

	Endpoints []EndpointView // last 15 minutes

	HaveCost   bool // the cost engine is configured
	Plans      []ledger.WindowStatus
	SpendToday float64

	HaveAlerts bool
	Alerts     []store.Alert // firing and pending

	HaveClaims   bool
	Contradicted int // contradicted claims made in the window

	HaveLigus bool
	Proposals []store.LigusProposal // created in the last 7 days

	// GRPC is the OTLP/gRPC receiver address (host:port) the connect
	// hints name; empty means the default.
	GRPC string
}

// staleAfter is how long open work may go without progress before the
// home page stops treating it as in flight: it is most likely abandoned
// (an agent that crashed or was closed mid-turn), which is unknown, not a
// failure that needs acting on now. It matches the stall evaluator's
// abandon threshold.
var staleAfter = rungraph.DefaultStallPolicy().AbandonAfter

// lastActivity is when an open turn last showed progress.
func lastActivity(t model.Turn) time.Time {
	at := t.Start
	if t.LastProgress.After(at) {
		at = t.LastProgress
	}
	return at
}

func staleOpen(t model.Turn, now time.Time) bool {
	at := lastActivity(t)
	return !at.IsZero() && now.Sub(at) > staleAfter
}

// connectCommand is the hint command that connects an agent to this
// server (wrap sets the telemetry environment for one command).
func connectCommand(grpc string) string {
	if grpc == "" || grpc == "127.0.0.1:4317" {
		return "swarmwatch wrap -- claude"
	}
	return "swarmwatch wrap -grpc http://" + grpc + " -- claude"
}

func connectHint(in InspectionInput) *Enable {
	return &Enable{Text: "Connect an agent: run it through swarmwatch (also copilot, gemini; see swarmwatch help agents)", Command: connectCommand(in.GRPC)}
}

// Inspection thresholds. Conservative starting points, in one place.
const (
	queenrightWithin = time.Hour
	broodMinTurns    = 5
	gateRedAfter     = time.Hour
	queueWarnMS      = 30_000
	handoffWarnMS    = 10 * 60_000
	fanOutWarn       = 10
	fanOutBad        = 20 // = alert rule runaway-fanout
	depthWarn        = 4
	depthBad         = 6 // = alert rule runaway-depth
)

// Inspect computes the eight tiles in §16's order.
func Inspect(in InspectionInput) Inspection {
	out := Inspection{At: in.Now, Window: span(in.Window), Tiles: []Tile{
		queenright(in), brood(in), stores(in), congestion(in), swarmCells(in), pests(in), temperament(in), entrance(in),
	}}
	out.Status = TileUnknown
	for _, t := range out.Tiles {
		if t.Status.rank() > out.Status.rank() {
			out.Status = t.Status
		}
	}
	return out
}

func queenright(in InspectionInput) Tile {
	t := Tile{Key: "queenright", Title: "Work finishing", Check: "Queenright (eggs seen)",
		Question: "Are agents still finishing work?", Link: "#/runs"}
	var active, stale int
	var quietSince time.Time
	for _, x := range in.OpenTurns {
		if staleOpen(x, in.Now) {
			stale++
			if at := lastActivity(x); quietSince.IsZero() || at.After(quietSince) {
				quietSince = at
			}
			continue
		}
		active++
	}
	t.Facts = append(t.Facts, TileFact{"Open turns", fmt.Sprint(active)})
	if stale > 0 {
		t.Facts = append(t.Facts, TileFact{"Open, no recent activity", fmt.Sprint(stale)})
	}
	t.Facts = append(t.Facts, TileFact{"Coordinator lease", "no source yet"})
	if !in.LastDone.IsZero() {
		t.Facts = append(t.Facts, TileFact{"Last completed turn", ago(in.Now.Sub(in.LastDone))})
	}
	since := in.Now.Sub(in.LastDone)
	switch {
	case !in.LastDone.IsZero() && since <= queenrightWithin:
		t.Status, t.Reason = TileOK, "A turn completed "+ago(since)
	case active > 0:
		t.Status = TileBad
		t.Reason = fmt.Sprintf("%s open, none completed in the last %s", plural(active, "turn", "turns"), span(queenrightWithin))
	case stale > 0:
		// Open turns nothing has touched for a while are most likely
		// abandoned: grey, not red.
		t.Status, t.Badge = TileUnknown, "Idle"
		t.Reason = fmt.Sprintf("No recent activity: %s left open, quiet for %s (abandoned?)",
			plural(stale, "turn", "turns"), span(in.Now.Sub(quietSince)))
	case in.LastDone.IsZero():
		t.Status, t.Reason = TileUnknown, "No completed turns recorded yet"
		t.Enable = connectHint(in)
	default:
		t.Status, t.Reason, t.Badge = TileUnknown, "Idle: no open work; last turn completed "+ago(since), "Idle"
	}
	return t
}

func brood(in InspectionInput) Tile {
	t := Tile{Key: "brood", Title: "Failures", Check: "Brood pattern",
		Question: "Is any agent failing?", Link: "#/agents"}
	turns := append([]model.Turn(nil), in.Turns...)
	sort.SliceStable(turns, func(i, j int) bool { return turns[i].Start.Before(turns[j].Start) })
	rows := map[string]*OutcomeRow{}
	var total, fails int
	for _, x := range turns {
		k := agentKey(x)
		r := rows[k]
		if r == nil {
			r = &OutcomeRow{Agent: k}
			rows[k] = r
		}
		cell := string(x.Outcome)
		switch {
		case x.Open && staleOpen(x, in.Now):
			cell = "stale" // no recent activity: not a failure
		case x.Open && cell == "":
			cell = "open"
		}
		if cell == "" {
			cell = "unknown"
		}
		r.Cells = append(r.Cells, cell)
		if x.Open || x.Outcome == model.OutcomeUnknown {
			continue
		}
		r.Total++
		total++
		if failed(x.Outcome) {
			r.Failed++
			fails++
		}
	}
	const maxCells = 48
	for _, r := range rows {
		if len(r.Cells) > maxCells {
			r.Cells = r.Cells[len(r.Cells)-maxCells:]
		}
		t.Grid = append(t.Grid, *r)
	}
	sort.Slice(t.Grid, func(i, j int) bool {
		if t.Grid[i].Failed != t.Grid[j].Failed {
			return t.Grid[i].Failed > t.Grid[j].Failed
		}
		return t.Grid[i].Agent < t.Grid[j].Agent
	})
	t.Facts = append(t.Facts, TileFact{"Finished turns", fmt.Sprint(total)}, TileFact{"Failed", fmt.Sprint(fails)})
	if total < broodMinTurns {
		t.Status = TileUnknown
		t.Reason = fmt.Sprintf("Too few finished turns to judge (%d in %s)", total, span(in.Window))
		if total == 0 {
			t.Enable = connectHint(in)
		}
		return t
	}
	rate := float64(fails) / float64(total)
	// A solid column: an agent with enough turns failing at least half the
	// time, holding most of the failures. That is an agent problem; the
	// same rate scattered across agents is a platform problem.
	var column []string
	colFails := 0
	for _, r := range t.Grid {
		if r.Total >= 3 && float64(r.Failed) >= 0.5*float64(r.Total) {
			column = append(column, fmt.Sprintf("%s (%d/%d)", r.Agent, r.Failed, r.Total))
			colFails += r.Failed
		}
	}
	failingAgents := 0
	for _, r := range t.Grid {
		if r.Failed > 0 {
			failingAgents++
		}
	}
	switch {
	case len(column) > 0 && float64(colFails) >= 0.7*float64(fails):
		t.Status = TileBad
		t.Reason = "Agent problem: " + strings.Join(column, ", ") + " failing"
	case rate >= 0.2:
		t.Status = TileBad
		t.Reason = fmt.Sprintf("Platform problem: %s of turns failed, scattered across %s", pct(rate), plural(failingAgents, "agent", "agents"))
	case rate >= 0.05 && failingAgents == 1:
		t.Status = TileWarn
		for _, r := range t.Grid {
			if r.Failed > 0 {
				t.Reason = fmt.Sprintf("Failures from one agent: %s (%d/%d)", r.Agent, r.Failed, r.Total)
			}
		}
	case rate >= 0.05:
		t.Status = TileWarn
		t.Reason = fmt.Sprintf("Spotty: %s of turns failed across %s", pct(rate), plural(failingAgents, "agent", "agents"))
	default:
		t.Status = TileOK
		t.Reason = fmt.Sprintf("%d of %d turns succeeded", total-fails, total)
	}
	return t
}

func stores(in InspectionInput) Tile {
	t := Tile{Key: "stores", Title: "Spend and plan limits", Check: "Stores (honey and pollen)",
		Question: "Am I near a plan limit or over budget?", Link: "#/cost"}
	if !in.HaveCost {
		t.Status, t.Reason = TileUnknown, "Cost engine not configured"
		t.Enable = &Enable{Text: "Start serve with a cost config (plans, accounts, hosts, tariffs)", Command: "swarmwatch serve -cost-config cost.json"}
		return t
	}
	t.Facts = append(t.Facts, TileFact{"Spend today", fmt.Sprintf("$%.2f", in.SpendToday)})
	if len(in.Plans) == 0 {
		t.Status = TileUnknown
		t.Reason = fmt.Sprintf("No plan windows reported; $%.2f spent today", in.SpendToday)
		t.Enable = &Enable{Text: "Forward Claude Code plan windows: add this status line to ~/.claude/settings.json",
			Command: `"statusLine": {"type": "command", "command": "swarmwatch statusline"}`}
		return t
	}
	plans := append([]ledger.WindowStatus(nil), in.Plans...)
	sort.SliceStable(plans, func(i, j int) bool { return plans[i].UsedRatio > plans[j].UsedRatio })
	name := func(w ledger.WindowStatus) string {
		n := w.Plan
		if n == "" {
			n = w.Account
		}
		if n == "" {
			n = "plan"
		}
		return n + " " + w.Window
	}
	for _, w := range plans {
		v := pct(w.UsedRatio)
		if !w.ResetsAt.IsZero() {
			v += ", resets in " + span(w.ResetsAt.Sub(in.Now))
		}
		if w.Forecast.ExhaustsBeforeReset && !w.Forecast.ExhaustAt.IsZero() {
			v += ", runs out in " + span(w.Forecast.ExhaustAt.Sub(in.Now))
		}
		t.Facts = append(t.Facts, TileFact{name(w), v})
	}
	top := plans[0]
	for _, w := range plans {
		if w.Forecast.ExhaustsBeforeReset {
			t.Status = TileBad
			t.Reason = fmt.Sprintf("%s at %s, forecast to run out before it resets", name(w), pct(w.UsedRatio))
			return t
		}
	}
	switch {
	case top.UsedRatio >= 0.95:
		t.Status = TileBad
	case top.UsedRatio >= 0.8:
		t.Status = TileWarn
	default:
		t.Status = TileOK
	}
	t.Reason = fmt.Sprintf("Fullest: %s at %s", name(top), pct(top.UsedRatio))
	if !top.ResetsAt.IsZero() {
		t.Reason += ", resets in " + span(top.ResetsAt.Sub(in.Now))
	}
	return t
}

func congestion(in InspectionInput) Tile {
	t := Tile{Key: "space", Title: "Queues and waits", Check: "Space (congestion, backfill)",
		Question: "What's the bottleneck?", Link: "#/health"}
	type finding struct {
		status TileStatus
		reason string
		link   string
	}
	var fs []finding
	// Gates and endpoint queues from the stall evaluator.
	var gates, queued int
	var oldestGate model.Stall
	for _, s := range in.Stalls {
		switch s.Reason {
		case model.StallAwaitingGate:
			gates++
			if oldestGate.SubjectID == "" || s.Since.Before(oldestGate.Since) {
				oldestGate = s
			}
		case model.StallQueuedOnEndpoint:
			queued++
		}
	}
	t.Facts = append(t.Facts, TileFact{"Runs awaiting a gate", fmt.Sprint(gates)}, TileFact{"Runs queued on an endpoint", fmt.Sprint(queued)})
	if gates > 0 {
		wait := in.Now.Sub(oldestGate.Since)
		st := TileWarn
		if wait >= gateRedAfter {
			st = TileBad
		}
		link := "#/runs"
		if oldestGate.RootID != "" {
			link = "#/runs/" + oldestGate.RootID
		}
		fs = append(fs, finding{st, fmt.Sprintf("%s awaiting review; oldest waiting %s", plural(gates, "gate", "gates"), span(wait)), link})
	}
	if queued > 0 {
		fs = append(fs, finding{TileBad, plural(queued, "run", "runs") + " queued on a busy inference endpoint", "#/health"})
	}
	// Endpoint occupancy and queues.
	for _, e := range in.Endpoints {
		l := e.Latest
		if l.At.IsZero() {
			continue
		}
		v := ""
		occ := -1.0
		if l.SlotsTotal > 0 && l.SlotsBusy >= 0 {
			occ = l.SlotsBusy / l.SlotsTotal
			v = fmt.Sprintf("%.0f/%.0f slots busy", l.SlotsBusy, l.SlotsTotal)
		} else if l.Running >= 0 {
			v = fmt.Sprintf("%.0f running", l.Running)
		}
		if l.Waiting > 0 {
			v += fmt.Sprintf(", %.0f waiting", l.Waiting)
		}
		if l.Pressure >= 0 {
			v += ", " + pct(l.Pressure) + " cache/context"
		}
		if v == "" {
			continue
		}
		t.Facts = append(t.Facts, TileFact{e.Endpoint, strings.TrimPrefix(v, ", ")})
		if l.Waiting > 0 || occ >= 0.9 || l.Pressure >= 0.95 {
			fs = append(fs, finding{TileWarn, e.Endpoint + ": " + strings.TrimPrefix(v, ", "), "#/health"})
		}
	}
	// Turn queue time.
	var qs []float64
	for _, x := range in.Turns {
		if x.QueueMS != nil {
			qs = append(qs, float64(*x.QueueMS))
		}
	}
	if q := quantiles(qs); q.N > 0 {
		t.Facts = append(t.Facts, TileFact{"Turn queue p95", span(time.Duration(q.P95) * time.Millisecond)})
		if q.P95 >= queueWarnMS {
			fs = append(fs, finding{TileWarn, "Turns wait to start: queue p95 " + span(time.Duration(q.P95)*time.Millisecond), "#/agents"})
		}
	}
	// Hand-off wait (tremble indicator): which downstream agent is slow to
	// pick up work.
	agentOf := map[string]string{}
	for _, r := range in.Runs {
		agentOf[r.ID] = r.AgentName
	}
	byTarget := map[string][]float64{}
	var all []float64
	for _, e := range in.Edges {
		if e.ReadyAt.IsZero() || e.ClaimedAt.IsZero() {
			continue
		}
		w := float64(e.WaitMS)
		all = append(all, w)
		k := agentOf[e.To]
		if k == "" {
			k = string(e.Kind)
		}
		byTarget[k] = append(byTarget[k], w)
	}
	if q := quantiles(all); q.N > 0 {
		t.Facts = append(t.Facts, TileFact{"Hand-off wait p95", span(time.Duration(q.P95) * time.Millisecond)})
		worst, worstQ := "", Quantiles{}
		for k, v := range byTarget {
			if qq := quantiles(v); qq.P95 > worstQ.P95 || (qq.P95 == worstQ.P95 && k < worst) {
				worst, worstQ = k, qq
			}
		}
		if worstQ.P95 >= handoffWarnMS {
			fs = append(fs, finding{TileWarn, fmt.Sprintf("Hand-offs to %s wait p95 %s", worst,
				span(time.Duration(worstQ.P95)*time.Millisecond)), "#/runs"})
		}
	}
	if len(fs) == 0 {
		if len(in.Turns) == 0 && len(in.Endpoints) == 0 {
			t.Status, t.Reason = TileUnknown, "No turns or endpoints to judge"
			t.Enable = &Enable{Text: "Scrape a local model server (llama.cpp, vLLM, Ollama) for queue and cache readings",
				Command: "swarmwatch serve -scrape gpu0=http://127.0.0.1:8080/metrics,llamacpp"}
			return t
		}
		t.Status, t.Reason = TileOK, "No queues building"
		return t
	}
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].status.rank() > fs[j].status.rank() })
	t.Status, t.Reason, t.Link = fs[0].status, "Bottleneck: "+fs[0].reason, fs[0].link
	return t
}

func swarmCells(in InspectionInput) Tile {
	t := Tile{Key: "swarm", Title: "Run tree shape", Check: "Swarm cells",
		Question: "Is a run tree or the roster growing out of shape?", Link: "#/runs"}
	shapes := metrics.Shapes(in.Runs, in.Now.Add(-in.Window))
	var maxFan, maxDepth metrics.TreeShape
	for _, s := range shapes {
		if s.FanOut > maxFan.FanOut {
			maxFan = s
		}
		if s.Depth > maxDepth.Depth {
			maxDepth = s
		}
	}
	// Roster growth: distinct agents active this week vs last week.
	week := 7 * 24 * time.Hour
	cur, prev := map[string]bool{}, map[string]bool{}
	for _, r := range in.Runs {
		a := r.AgentName
		if a == "" {
			a = r.Runtime
		}
		switch age := in.Now.Sub(r.End); {
		case age <= week:
			cur[a] = true
		case age <= 2*week:
			prev[a] = true
		}
	}
	t.Facts = append(t.Facts,
		TileFact{"Active trees", fmt.Sprint(len(shapes))},
		TileFact{"Max fan-out", fmt.Sprint(maxFan.FanOut)},
		TileFact{"Max depth", fmt.Sprint(maxDepth.Depth)},
		TileFact{"Agents this week / last", fmt.Sprintf("%d / %d", len(cur), len(prev))},
		TileFact{"Dilution, clustering", "no source yet"})
	if len(shapes) == 0 && len(cur) == 0 {
		t.Status, t.Reason = TileUnknown, "No active run trees in "+span(in.Window)
		t.Enable = connectHint(in)
		return t
	}
	growth := len(cur) - len(prev)
	switch {
	case maxFan.FanOut >= fanOutBad:
		t.Status, t.Reason, t.Link = TileBad, fmt.Sprintf("Runaway fan-out: %d children in one run", maxFan.FanOut), "#/runs/"+maxFan.RootID
	case maxDepth.Depth >= depthBad:
		t.Status, t.Reason, t.Link = TileBad, fmt.Sprintf("Runaway depth: %d levels", maxDepth.Depth), "#/runs/"+maxDepth.RootID
	case maxFan.FanOut >= fanOutWarn:
		t.Status, t.Reason, t.Link = TileWarn, fmt.Sprintf("Wide tree: fan-out %d", maxFan.FanOut), "#/runs/"+maxFan.RootID
	case maxDepth.Depth >= depthWarn:
		t.Status, t.Reason, t.Link = TileWarn, fmt.Sprintf("Deep tree: depth %d", maxDepth.Depth), "#/runs/"+maxDepth.RootID
	case len(prev) > 0 && growth >= 2 && float64(growth) >= 0.5*float64(len(prev)):
		t.Status, t.Reason = TileWarn, fmt.Sprintf("Roster growing: %d agents active this week, %d last week", len(cur), len(prev))
	default:
		t.Status = TileOK
		t.Reason = fmt.Sprintf("Trees in shape: fan-out ≤ %d, depth ≤ %d", maxFan.FanOut, maxDepth.Depth)
	}
	return t
}

func pests(in InspectionInput) Tile {
	t := Tile{Key: "pests", Title: "Alerts and anomalies", Check: "Pests and disease",
		Question: "Is anything abnormal?", Link: "#/alerts"}
	var firing, critical, pending []store.Alert
	for _, a := range in.Alerts {
		switch a.State {
		case store.AlertFiring:
			firing = append(firing, a)
			if a.Severity == "critical" {
				critical = append(critical, a)
			}
		case store.AlertPending:
			pending = append(pending, a)
		}
	}
	down := 0
	for _, e := range in.Endpoints {
		if e.Up == 0 {
			down++
		}
	}
	errTypes := map[string]int{}
	for _, x := range in.Turns {
		if x.ErrorType != "" {
			errTypes[x.ErrorType]++
		}
	}
	topErr, topN := "", 0
	for k, n := range errTypes {
		if n > topN || (n == topN && k < topErr) {
			topErr, topN = k, n
		}
	}
	if in.HaveAlerts {
		t.Facts = append(t.Facts, TileFact{"Alerts firing", fmt.Sprint(len(firing))}, TileFact{"Alerts pending", fmt.Sprint(len(pending))})
	}
	if in.HaveClaims {
		t.Facts = append(t.Facts, TileFact{"Contradicted claims", fmt.Sprint(in.Contradicted)})
	}
	t.Facts = append(t.Facts, TileFact{"Endpoints down", fmt.Sprint(down)})
	if topErr != "" {
		t.Facts = append(t.Facts, TileFact{"Top error", fmt.Sprintf("%s ×%d", topErr, topN)})
	}
	t.Facts = append(t.Facts, TileFact{"Guard rejects, hygiene", "no source yet"})
	first := func(as []store.Alert) string {
		s := as[0].Summary
		if s == "" {
			s = as[0].Rule
		}
		if len(as) > 1 {
			s += fmt.Sprintf(" (+%d more)", len(as)-1)
		}
		return s
	}
	switch {
	case len(critical) > 0:
		t.Status, t.Reason = TileBad, first(critical)
	case down > 0:
		t.Status, t.Reason, t.Link = TileBad, plural(down, "inference endpoint", "inference endpoints")+" down", "#/health"
	case len(firing) > 0:
		t.Status, t.Reason = TileWarn, first(firing)
	case in.Contradicted > 0:
		t.Status, t.Reason, t.Link = TileWarn, plural(in.Contradicted, "agent claim", "agent claims")+" contradicted by the log", "#/calibration"
	case !in.HaveAlerts:
		t.Status, t.Reason = TileUnknown, "Alert history not available from this store"
	default:
		t.Status, t.Reason = TileOK, "No alerts firing"
		if len(pending) > 0 {
			t.Reason += fmt.Sprintf("; %d pending", len(pending))
		}
	}
	return t
}

func temperament(in InspectionInput) Tile {
	t := Tile{Key: "temperament", Title: "Review pushback", Check: "Temperament",
		Question: "Are reviewers pushing back on agents' proposals?", Link: "#/agents"}
	if !in.HaveLigus {
		t.Status, t.Reason = TileUnknown, "No proposal source (Ligus exporter not attached)"
		t.Enable = &Enable{Text: "Read proposals and reviews from Ligus (content-free facts export)", Command: "swarmwatch ligus"}
		return t
	}
	stats := ligus.SummarizeProposals(in.Proposals)
	tot := stats[0]
	if tot.Proposals == 0 {
		t.Status, t.Reason = TileUnknown, "No proposals in the last 7 days"
		return t
	}
	decided := tot.Approved + tot.Rejected
	rejRate := 0.0
	if decided > 0 {
		rejRate = float64(tot.Rejected) / float64(decided)
	}
	loops := float64(tot.ReviseLoops) / float64(tot.Proposals)
	t.Facts = append(t.Facts,
		TileFact{"Proposals (7 d)", fmt.Sprint(tot.Proposals)},
		TileFact{"Approved / rejected", fmt.Sprintf("%d / %d", tot.Approved, tot.Rejected)},
		TileFact{"Change requests", fmt.Sprint(tot.Revises)},
		TileFact{"Revised versions", fmt.Sprint(tot.ReviseLoops)},
		TileFact{"Open", fmt.Sprint(tot.Open)})
	worst := max(rejRate, loops)
	switch {
	case decided == 0 && tot.ReviseLoops == 0:
		t.Status, t.Reason = TileUnknown, fmt.Sprintf("%s, none decided yet", plural(tot.Proposals, "proposal", "proposals"))
		return t
	case worst >= 0.5:
		t.Status = TileBad
	case worst >= 0.25:
		t.Status = TileWarn
	default:
		t.Status = TileOK
	}
	t.Reason = fmt.Sprintf("%s rejected, %s revised (%d proposals)", pct(rejRate), pct(loops), tot.Proposals)
	return t
}

func entrance(in InspectionInput) Tile {
	t := Tile{Key: "entrance", Title: "Hosts and traffic", Check: "Entrance traffic",
		Question: "Who's down? Is work still flowing?", Link: "#/hosts"}
	// Turns per hour over the last 24 hours.
	series := make([]int, 24)
	start := in.Now.Add(-24 * time.Hour)
	byHost := map[string]int{}
	for _, x := range in.Traffic {
		if x.Start.Before(start) || x.Start.After(in.Now) {
			continue
		}
		i := min(int(x.Start.Sub(start)/time.Hour), 23)
		series[i]++
		if x.HostID != "" {
			byHost[x.HostID]++
		}
	}
	t.Series = series
	sum := 0
	for _, n := range series {
		sum += n
	}
	timeout := rungraph.DefaultStallPolicy().HostTimeout
	var offline []string
	for _, h := range in.Hosts {
		if hostOffline(h, in.Now, timeout) {
			offline = append(offline, h.HostID)
		}
	}
	sort.Strings(offline)
	strand := 0
	for _, s := range in.Stalls {
		if s.Reason == model.StallHostOffline {
			strand++
		}
	}
	t.Facts = append(t.Facts, TileFact{"Turns (24 h)", fmt.Sprint(sum)})
	if len(in.Hosts) > 0 {
		t.Facts = append(t.Facts, TileFact{"Hosts online", fmt.Sprintf("%d of %d", len(in.Hosts)-len(offline), len(in.Hosts))})
	}
	if len(offline) > 0 {
		t.Facts = append(t.Facts, TileFact{"Offline", strings.Join(offline, ", ")})
	}
	if strand > 0 {
		t.Facts = append(t.Facts, TileFact{"Work stranded on offline hosts", fmt.Sprint(strand)})
	}
	switch {
	case strand > 0:
		t.Status = TileBad
		t.Reason = fmt.Sprintf("Down: %s; %s stranded", strings.Join(offline, ", "), plural(strand, "run or turn", "runs or turns"))
		if len(offline) == 0 {
			t.Reason = plural(strand, "run or turn", "runs or turns") + " stranded on an offline host"
		}
	case len(offline) > 0:
		t.Status = TileWarn
		t.Reason = "Down: " + strings.Join(offline, ", ")
	case len(in.Hosts) == 0 && sum == 0:
		t.Status, t.Reason = TileUnknown, "No hosts report heartbeats and no turns in 24 h"
		t.Enable = connectHint(in)
	case len(in.Hosts) == 0:
		t.Status, t.Reason = TileUnknown, fmt.Sprintf("%d turns in 24 h; no hosts report heartbeats", sum)
		t.Enable = &Enable{Text: "Host liveness comes from heartbeats: the Ligus exporter sends them (any OTLP source can; see swarmwatch help agents)", Command: "swarmwatch ligus"}
	default:
		t.Status = TileOK
		t.Reason = fmt.Sprintf("All %s online; %d turns in 24 h", plural(len(in.Hosts), "host", "hosts"), sum)
	}
	return t
}

func hostOffline(h model.HostLiveness, now time.Time, timeout time.Duration) bool {
	if !h.OfflineAt.IsZero() && !h.OfflineAt.Before(h.LastSeen) {
		return true
	}
	return timeout > 0 && !h.LastSeen.IsZero() && now.Sub(h.LastSeen) > timeout
}

// gatherInspection reads the store for Inspect.
func (s *Server) gatherInspection(ctx context.Context, now time.Time, window time.Duration) (InspectionInput, error) {
	in := InspectionInput{Now: now, Window: window}
	if s.Setup != nil {
		in.GRPC = s.Setup.OTLPGRPC
	}
	var err error
	if in.Turns, err = s.Store.Turns(ctx, store.TurnFilter{Since: now.Add(-max(window, 24*time.Hour)), Until: now, Limit: 10000}); err != nil {
		return in, err
	}
	// Brood and congestion look at the window; entrance at the last 24 h.
	cut := now.Add(-window)
	inWindow := func(ts []model.Turn) []model.Turn {
		var out []model.Turn
		for _, x := range ts {
			if !x.Start.Before(cut) {
				out = append(out, x)
			}
		}
		return out
	}
	done, err := s.Store.Turns(ctx, store.TurnFilter{Open: new(false), Until: now, Limit: 50})
	if err != nil {
		return in, err
	}
	for _, x := range done {
		end := x.End
		if end.IsZero() {
			end = x.Start
		}
		if !end.After(now) && end.After(in.LastDone) {
			in.LastDone = end
		}
	}
	if in.Endpoints, err = s.endpoints(ctx, now.Add(-15*time.Minute), now); err != nil {
		return in, err
	}
	ow, err := s.Store.OpenWork(ctx)
	if err != nil {
		return in, err
	}
	in.OpenTurns, in.Hosts = ow.Turns, ow.Hosts
	if in.Stalls, err = s.Store.Stalls(ctx, store.StallFilter{}); err != nil {
		return in, err
	}
	if ms, ok := s.Store.(store.MetricsStore); ok {
		if in.Runs, err = ms.ActiveTrees(ctx, now.Add(-14*24*time.Hour)); err != nil {
			return in, err
		}
		roots := map[string]bool{}
		for _, r := range in.Runs {
			if !r.End.Before(cut) && len(roots) < 50 {
				roots[r.RootID] = true
			}
		}
		for root := range roots {
			tr, err := s.Store.Tree(ctx, root)
			if err != nil {
				continue // tree vanished between reads
			}
			in.Edges = append(in.Edges, tr.Edges...)
		}
		if s.Cost != nil {
			if cs, ok := s.Cost.Store.(store.Cost); ok {
				in.HaveCost = true
				if in.Plans, err = ledger.PlanWindows(ctx, s.Cost.Store, cs, s.Cost.Config, now); err != nil {
					return in, err
				}
				totals, err := ms.CostTotals(ctx, metrics.Midnight(now, time.Local))
				if err != nil {
					return in, err
				}
				for _, c := range totals {
					in.SpendToday += c.AmountUSD
				}
			}
		}
	}
	if as, ok := s.Store.(store.AlertStore); ok {
		in.HaveAlerts = true
		if in.Alerts, err = as.Alerts(ctx, false); err != nil {
			return in, err
		}
	}
	if cs, ok := s.Store.(store.CalibrationStore); ok {
		in.HaveClaims = true
		cl, err := cs.Claims(ctx, store.ClaimFilter{State: "contradicted", Since: cut})
		if err != nil {
			return in, err
		}
		in.Contradicted = len(cl)
	}
	if ls, ok := s.Store.(store.LigusStore); ok {
		if in.Proposals, err = ls.LigusProposals(ctx, store.LigusFilter{Since: now.Add(-7 * 24 * time.Hour)}); err != nil {
			return in, err
		}
		hosts, err := ls.LigusHosts(ctx, "")
		if err != nil {
			return in, err
		}
		in.HaveLigus = len(in.Proposals) > 0 || len(hosts) > 0
	}
	in.Traffic = in.Turns
	in.Turns = inWindow(in.Turns)
	return in, nil
}

func (s *Server) inspection(w http.ResponseWriter, r *http.Request) {
	now, err := asOf(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	window, err := windowParam(r, 24*time.Hour)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	in, err := s.gatherInspection(r.Context(), now, window)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, Inspect(in))
}
