package colony

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// The dance floor (bee-inspired-design §2): a published score per agent and
// task class that a router (Ligus, or anything else) can read and sample
// from. swarmwatch publishes the dance; the router decides.
//
// A waggle dance's vigour tracks the measured quality of the source and
// fades unless renewed. Here every measured outcome is an observation:
//
//	turn      a completed turn: success = 1; error, empty, refused, abandoned, timeout = 0
//	proposal  a decided proposal: approved or applied = 1, rejected = 0, reverted later = 0
//	<kind>    a WS7 outcome row on a turn (ci, revert, edit_distance, ...), live source only
//
// and the score is a recency-weighted Laplace estimate:
//
//	w_i   = 0.5^(age_i / half-life)
//	score = (Σ w_i·s_i + 1) / (Σ w_i + 2)
//
// so a cell with no evidence sits at 0.5 and old evidence decays toward it:
// stale enthusiasm can't lock the colony (§0 "signals that decay").
//
// Self-reports never count, with one exception (maintainer amendment to §2):
// when Dance.UseCalibratedSelfReports is on, a self-report whose agent ×
// model × task-type cell is calibrated (WS7 minimum, default 30 outcomes)
// and whose subject has no measured outcome yet counts once, as its
// confidence re-mapped through the cell's reliability curve, at
// SelfReportWeight. Measured outcomes always come first.
//
// Task class comes from swarmwatch.task.class (docs/spike/colony-contracts.md)
// on the turn's lifecycle events, the proposal's created event or the run;
// "any" when no source says.

// Task class attribute and default.
const (
	AttrTaskClass = "swarmwatch.task.class"
	ClassAny      = "any"
)

// Observation kinds.
const (
	ObsTurn       = "turn"
	ObsProposal   = "proposal"
	ObsSelfReport = "self_report"
)

// Observation is one measured outcome of an agent's work.
type Observation struct {
	Agent   string    `json:"agent"`
	Class   string    `json:"task_class"`
	Kind    string    `json:"kind"`
	Subject string    `json:"subject"`
	Success float64   `json:"success"` // 0-1 (fractional only for a re-mapped self-report)
	Weight  float64   `json:"weight"`  // before decay; 1 for measured outcomes
	Time    time.Time `json:"time"`
	CostUSD float64   `json:"cost_usd,omitempty"`
}

// DanceCell is one agent × task class score.
type DanceCell struct {
	Agent     string `json:"agent"`
	TaskClass string `json:"task_class"`
	// Score is the published dance score (0-1); 0.5 means no evidence.
	Score float64 `json:"score"`
	// Weight is Σ decayed weights behind the score.
	Weight    float64        `json:"weight"`
	Outcomes  int            `json:"outcomes"` // observations in the window, measured only
	Successes int            `json:"successes"`
	ByKind    map[string]int `json:"by_kind"`
	// AcceptanceRate is approved-or-applied / decided proposals; -1 when
	// none were decided.
	AcceptanceRate float64 `json:"acceptance_rate"`
	CostUSD        float64 `json:"cost_usd"`
	// CostPerSuccess is CostUSD over measured successes; -1 when none.
	CostPerSuccess float64   `json:"cost_per_success_usd"`
	LastOutcome    time.Time `json:"last_outcome"`
	// SelfReports counts calibrated self-reports that entered the score.
	SelfReports int `json:"self_reports,omitempty"`
	// Peril is set while a route the agent depends on has a firing alert
	// (§4); Score is then held at the peril floor and RawScore keeps the
	// measured value.
	Peril    []Peril  `json:"peril,omitempty"`
	RawScore *float64 `json:"raw_score,omitempty"`
}

// DanceOptions tune Dance.
type DanceOptions struct {
	Now      time.Time
	HalfLife time.Duration
}

// Dance scores observations per agent × task class. Pure.
func Dance(obs []Observation, o DanceOptions) []DanceCell {
	type key struct{ a, c string }
	by := map[key]*DanceCell{}
	sums := map[key][2]float64{} // Σw·s, Σw
	decided := map[key][2]int{}
	for _, ob := range obs {
		k := key{ob.Agent, ob.Class}
		c := by[k]
		if c == nil {
			c = &DanceCell{Agent: ob.Agent, TaskClass: ob.Class, ByKind: map[string]int{}}
			by[k] = c
		}
		age := max(o.Now.Sub(ob.Time), 0)
		w := ob.Weight
		if o.HalfLife > 0 {
			w *= math.Pow(0.5, float64(age)/float64(o.HalfLife))
		}
		s := sums[k]
		s[0] += w * ob.Success
		s[1] += w
		sums[k] = s
		c.ByKind[ob.Kind]++
		if ob.Kind == ObsSelfReport {
			c.SelfReports++
			continue
		}
		c.Outcomes++
		if ob.Success >= 1 {
			c.Successes++
		}
		c.CostUSD += ob.CostUSD
		if ob.Time.After(c.LastOutcome) {
			c.LastOutcome = ob.Time
		}
		if ob.Kind == ObsProposal {
			d := decided[k]
			d[1]++
			if ob.Success >= 1 {
				d[0]++
			}
			decided[k] = d
		}
	}
	out := make([]DanceCell, 0, len(by))
	for k, c := range by {
		s := sums[k]
		c.Weight = s[1]
		c.Score = (s[0] + 1) / (s[1] + 2)
		c.AcceptanceRate, c.CostPerSuccess = -1, -1
		if d := decided[k]; d[1] > 0 {
			c.AcceptanceRate = float64(d[0]) / float64(d[1])
		}
		if c.Successes > 0 {
			c.CostPerSuccess = c.CostUSD / float64(c.Successes)
		}
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agent != out[j].Agent {
			return out[i].Agent < out[j].Agent
		}
		return out[i].TaskClass < out[j].TaskClass
	})
	return out
}

// turnSuccess maps a final turn outcome to a measured success; ok is false
// for turns not classified yet.
func turnSuccess(o model.Outcome) (float64, bool) {
	switch o {
	case model.OutcomeSuccess:
		return 1, true
	case model.OutcomeError, model.OutcomeEmpty, model.OutcomeRefused, model.OutcomeAbandoned, model.OutcomeTimeout:
		return 0, true
	}
	return 0, false
}

// DanceReport is the dance-floor view.
type DanceReport struct {
	Since    time.Time   `json:"since"`
	Now      time.Time   `json:"now"`
	HalfLife string      `json:"half_life"`
	Cells    []DanceCell `json:"cells"`
	// SelfReportsUsed says whether calibrated self-reports may enter scores
	// (Dance.UseCalibratedSelfReports).
	SelfReportsUsed bool `json:"self_reports_used"`
}

// workData is what the dance floor and the hand-off matrix read.
type workData struct {
	turns     []model.Turn
	turnClass map[string]string // turn id → task class
	runClass  map[string]string
	propClass map[string]string // proposal id → task class
	turnCost  map[string]float64
	runs      map[string]store.RunStation
	agents    map[string]string // ligus agent id → name
	props     []store.LigusProposal
	outcomes  []store.Outcome
	rows      []model.CostRecord // effective ledger rows in the window
}

func (s *Service) loadWork(ctx context.Context, since, now time.Time) (*workData, error) {
	w := &workData{turnClass: map[string]string{}, propClass: map[string]string{}, turnCost: map[string]float64{},
		agents: map[string]string{}}
	var err error
	if w.turns, err = s.Store.Turns(ctx, store.TurnFilter{Since: since, Until: now, Limit: 10000}); err != nil {
		return nil, err
	}
	if w.runClass, err = s.Store.RunAttrValues(ctx, AttrTaskClass, since); err != nil {
		return nil, err
	}
	evs, err := s.Store.EventsByName(ctx, []string{rungraph.EventTurnTriggered, rungraph.EventTurnClaimed,
		rungraph.EventTurnCompleted, eventProposalCreated}, since, now.Add(time.Nanosecond), 0)
	if err != nil {
		return nil, err
	}
	for _, e := range evs {
		c := e.Attributes[AttrTaskClass]
		if c == "" {
			continue
		}
		if id := e.Attributes[rungraph.AttrTurnID]; id != "" && e.Name != eventProposalCreated {
			w.turnClass[id] = c
		}
		if id := e.Attributes[rungraph.AttrProposalID]; id != "" && e.Name == eventProposalCreated {
			w.propClass[id] = c
		}
	}
	rows, err := s.Store.EffectiveLedger(ctx, store.LedgerFilter{From: since, To: now})
	if err != nil {
		return nil, err
	}
	w.rows = rows
	for _, r := range rows {
		if r.TurnID != "" {
			w.turnCost[r.TurnID] += r.AmountUSD
		}
	}
	ids := map[string]bool{}
	for _, t := range w.turns {
		ids[t.RunID] = true
	}
	if w.props, err = s.Store.LigusProposals(ctx, store.LigusFilter{}); err != nil {
		return nil, err
	}
	for _, p := range w.props {
		ids[p.RunID] = true
	}
	if w.runs, err = s.Store.RunStations(ctx, sortedKeys(ids)); err != nil {
		return nil, err
	}
	ags, err := s.Store.LigusAgents(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, a := range ags {
		w.agents[a.ID] = a.Name
	}
	if w.outcomes, err = s.Store.LiveOutcomes(ctx, since); err != nil {
		return nil, err
	}
	return w, nil
}

const eventProposalCreated = "swarmwatch.proposal.created"

func (w *workData) classOfTurn(t model.Turn) string {
	return firstNonEmpty(w.turnClass[t.ID], w.runClass[t.RunID], ClassAny)
}

func (w *workData) turnAgent(t model.Turn) string {
	return firstNonEmpty(t.AgentName, w.runs[t.RunID].AgentName, t.RunID)
}

func (w *workData) costOfTurn(t model.Turn) float64 {
	if c, ok := w.turnCost[t.ID]; ok {
		return c
	}
	return t.Usage.CostUSD
}

// observations turns the loaded work into measured observations in
// [since, now].
func (w *workData) observations(since, now time.Time) []Observation {
	var obs []Observation
	byTurn := map[string]model.Turn{}
	for _, t := range w.turns {
		byTurn[t.ID] = t
		succ, ok := turnSuccess(t.Outcome)
		if !ok || t.Open {
			continue
		}
		when := firstNonZeroTime(t.End, t.LastProgress, t.Start)
		obs = append(obs, Observation{Agent: w.turnAgent(t), Class: w.classOfTurn(t), Kind: ObsTurn, Subject: t.ID,
			Success: succ, Weight: 1, Time: when, CostUSD: w.costOfTurn(t)})
	}
	reverted := map[string]bool{}
	for _, o := range w.outcomes {
		if o.SubjectKind == "proposal" && o.Kind == calibrate.SignalRevert && !o.Success {
			reverted[o.SubjectID] = true
		}
		if o.SubjectKind != "turn" || o.Kind == calibrate.SignalJudge {
			continue // judges are fuzzy; proposals are scored from their decision
		}
		t, ok := byTurn[o.SubjectID]
		if !ok {
			continue
		}
		obs = append(obs, Observation{Agent: w.turnAgent(t), Class: w.classOfTurn(t), Kind: o.Kind, Subject: o.SubjectID,
			Success: b2f(o.Success), Weight: 1, Time: o.Time})
	}
	for _, p := range w.props {
		if p.DecidedAt.IsZero() || p.DecidedAt.Before(since) || p.DecidedAt.After(now) {
			continue
		}
		var succ float64
		switch p.Status {
		case "approved", "applied":
			succ = 1
		case "rejected":
		default:
			continue
		}
		if reverted[p.ID] {
			succ = 0
		}
		agent := firstNonEmpty(w.agents[p.ProducingAgentID], w.runs[p.RunID].AgentName, p.ProducingAgentID, p.RunID)
		obs = append(obs, Observation{Agent: agent, Class: firstNonEmpty(w.propClass[p.ID], w.runClass[p.RunID], ClassAny),
			Kind: ObsProposal, Subject: p.ID, Success: succ, Weight: 1, Time: p.DecidedAt})
	}
	return obs
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func firstNonZeroTime(ts ...time.Time) time.Time {
	for _, t := range ts {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// CalibratedSelfReports returns observations for self-reports whose cell
// is calibrated (at least minN live outcomes) and whose subject has no
// measured outcome among measured: the stated confidence re-mapped through
// the cell's reliability curve (the observed success rate of its bin).
// Pure.
func CalibratedSelfReports(rows []store.CalibrationRow, measured map[string]bool, minN int, weight float64, since time.Time) []Observation {
	var live []store.CalibrationRow
	for _, r := range rows {
		if r.Report.Source == "" || r.Report.Source == store.CalibrationLive {
			live = append(live, r)
		}
	}
	cells := calibrate.Cells(calibrate.Predictions(live), minN, calibrate.Options{Bootstrap: -1})
	type key struct{ a, m, t string }
	curve := map[key][]calibrate.Bin{}
	for _, c := range cells {
		if c.Score != nil && !c.Insufficient {
			curve[key{c.Agent, c.Model, c.TaskType}] = c.Score.Curve
		}
	}
	var out []Observation
	for _, r := range live {
		rep := r.Report
		if rep.Confidence == nil || len(r.Outcomes) > 0 || measured[rep.SubjectID] || rep.Time.Before(since) {
			continue
		}
		bins := curve[key{rep.Agent, rep.Model, calibrate.TaskTypeOf(rep.TaskType, rep.Agent)}]
		if len(bins) == 0 {
			continue
		}
		b := bins[calibrate.BinIndex(*rep.Confidence, len(bins))]
		if b.N == 0 {
			continue
		}
		out = append(out, Observation{Agent: rep.Agent, Class: firstNonEmpty(rep.TaskType, ClassAny), Kind: ObsSelfReport,
			Subject: rep.SubjectID, Success: b.Observed, Weight: weight, Time: rep.Time})
	}
	return out
}

// DanceFloor computes the dance view over [now-window, now].
func (s *Service) DanceFloor(ctx context.Context, now time.Time, window time.Duration) (DanceReport, error) {
	c := s.cfg().Dance
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	rep := DanceReport{Since: since, Now: now, HalfLife: c.HalfLife.String(), Cells: []DanceCell{},
		SelfReportsUsed: c.UseCalibratedSelfReports}
	w, err := s.loadWork(ctx, since, now)
	if err != nil {
		return rep, err
	}
	obs := w.observations(since, now)
	if c.UseCalibratedSelfReports {
		measured := map[string]bool{}
		for _, o := range obs {
			measured[o.Subject] = true
		}
		rows, err := s.Store.Calibration(ctx, store.CalibrationFilter{Source: store.CalibrationLive})
		if err != nil {
			return rep, err
		}
		obs = append(obs, CalibratedSelfReports(rows, measured, c.SelfReportMinN, c.SelfReportWeight, since)...)
	}
	rep.Cells = Dance(obs, DanceOptions{Now: now, HalfLife: c.HalfLife.Duration})
	perils, err := s.activePerils(ctx)
	if err != nil {
		return rep, err
	}
	if len(perils) > 0 {
		accts, err := s.Store.BillingAccounts(ctx)
		if err != nil {
			return rep, err
		}
		ApplyPerils(rep.Cells, perils, w.agentRoutes(accts), s.cfg().Peril.Floor)
	}
	return rep, nil
}

func (s *Service) danceSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.DanceFloor(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, c := range rep.Cells {
		l := []string{c.Agent, c.TaskClass}
		out = append(out,
			metrics.Sample{Name: "swarmwatch_agent_dance_score", Value: c.Score, Labels: l},
			metrics.Sample{Name: "swarmwatch_agent_dance_outcomes", Value: float64(c.Outcomes), Labels: l})
		if c.AcceptanceRate >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_agent_acceptance_ratio", Value: c.AcceptanceRate, Labels: l})
		}
		if c.CostPerSuccess >= 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_agent_cost_per_success_usd", Value: c.CostPerSuccess, Labels: l})
		}
	}
	return out, nil
}
