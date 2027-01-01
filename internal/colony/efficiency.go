package colony

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Efficiency by binding constraint (bee-inspired-design §15, §22 E5).
// Honeybees maximise net gain per unit of the resource that binds their
// lifetime (flight work), not gain per unit time. The useful-work
// denominator here is accepted proposals (approved or applied), successful
// workflow stages and merged lines (lines of applied proposals), and each
// billing model is divided by its own binding resource:
//
//	metered       $ per accepted proposal
//	subscription  plan-window % per accepted proposal (the flight budget), and its API-equivalent $
//	compute       kWh and $ per accepted proposal; idle energy shown apart, never charged to work
//
// Work is attributed through run trees: a tree that spent in a billing
// model owns the useful work produced in it. Rows split by
// swarmwatch.experiment.arm (E5: "many small turns" vs "fewer batched")
// when runs carry it.

// AttrExperimentArm labels a run with an experiment arm (contract).
const AttrExperimentArm = "swarmwatch.experiment.arm"

// Binding constraint per billing model.
var bindingOf = map[model.BillingModel]string{
	model.BillingMetered:      "usd",
	model.BillingSubscription: "window_pct",
	model.BillingCompute:      "kwh",
}

// Work is the useful work of a run tree.
type Work struct {
	Accepted int `json:"accepted_proposals"`
	Stages   int `json:"successful_stages"`
	Lines    int `json:"merged_lines"`
}

// EfficiencyRow is one billing model (and experiment arm).
type EfficiencyRow struct {
	BillingModel string `json:"billing_model"`
	Binding      string `json:"binding_constraint"` // usd | window_pct | kwh
	Arm          string `json:"arm,omitempty"`
	Work
	Trees       int     `json:"trees"`
	Turns       int     `json:"turns"`
	CostUSD     float64 `json:"cost_usd"`
	APIEquivUSD float64 `json:"api_equiv_usd,omitempty"`
	KWh         float64 `json:"kwh,omitempty"`
	// WindowPct is plan-window percentage consumed in the period, per
	// window ("5h", "7d"); subscription rows without an arm only (window
	// use can't be split between arms).
	WindowPct map[string]float64 `json:"window_pct,omitempty"`
	// Per accepted proposal; -1 when nothing was accepted.
	USDPerAccepted       float64            `json:"usd_per_accepted"`
	KWhPerAccepted       float64            `json:"kwh_per_accepted,omitempty"`
	WindowPctPerAccepted map[string]float64 `json:"window_pct_per_accepted,omitempty"`
	TurnsPerAccepted     float64            `json:"turns_per_accepted"`
}

// IdleCompute is energy not attributed to work.
type IdleCompute struct {
	KWh     float64 `json:"kwh"`
	CostUSD float64 `json:"cost_usd"`
	// Share of all compute energy that was idle.
	Share float64 `json:"share"`
}

// EfficiencyInput is what Efficiency computes from.
type EfficiencyInput struct {
	Rows      []model.CostRecord
	RootOf    map[string]string // run → tree root (missing = itself)
	ArmOf     map[string]string // root → arm
	Work      map[string]Work   // root → useful work
	WindowPct map[string]float64
}

// Efficiency divides each billing model's binding resource by the useful
// work of the trees that used it. Pure.
func Efficiency(in EfficiencyInput) ([]EfficiencyRow, IdleCompute) {
	type key struct {
		bm  model.BillingModel
		arm string
	}
	root := func(run string) string { return firstNonEmpty(in.RootOf[run], run) }
	by := map[key]*EfficiencyRow{}
	trees := map[key]map[string]bool{}
	turns := map[key]map[string]bool{}
	var idle IdleCompute
	var computeKWh float64
	for _, r := range in.Rows {
		if r.BillingModel == model.BillingCompute {
			computeKWh += r.KWh
		}
		if r.Bucket == model.BucketIdle {
			idle.KWh += r.KWh
			idle.CostUSD += r.AmountUSD
			continue
		}
		if r.RunID == "" {
			continue
		}
		rt := root(r.RunID)
		k := key{r.BillingModel, in.ArmOf[rt]}
		row := by[k]
		if row == nil {
			row = &EfficiencyRow{BillingModel: string(r.BillingModel), Binding: bindingOf[r.BillingModel], Arm: k.arm}
			by[k], trees[k], turns[k] = row, map[string]bool{}, map[string]bool{}
		}
		row.CostUSD += r.AmountUSD
		row.APIEquivUSD += r.APIEquivUSD
		row.KWh += r.KWh
		trees[k][rt] = true
		if r.TurnID != "" {
			turns[k][r.TurnID] = true
		}
	}
	if computeKWh > 0 {
		idle.Share = idle.KWh / computeKWh
	}
	out := make([]EfficiencyRow, 0, len(by))
	for k, row := range by {
		for rt := range trees[k] {
			w := in.Work[rt]
			row.Accepted += w.Accepted
			row.Stages += w.Stages
			row.Lines += w.Lines
		}
		row.Trees, row.Turns = len(trees[k]), len(turns[k])
		if row.BillingModel != string(model.BillingSubscription) {
			row.APIEquivUSD = 0 // equal to spend for metered rows; only meaningful for subscriptions
		}
		if k.bm == model.BillingSubscription && k.arm == "" && len(in.WindowPct) > 0 {
			row.WindowPct = in.WindowPct
		}
		row.USDPerAccepted, row.TurnsPerAccepted = -1, -1
		if row.Accepted > 0 {
			a := float64(row.Accepted)
			row.USDPerAccepted, row.TurnsPerAccepted = row.CostUSD/a, float64(row.Turns)/a
			if row.KWh > 0 {
				row.KWhPerAccepted = row.KWh / a
			}
			if row.WindowPct != nil {
				row.WindowPctPerAccepted = map[string]float64{}
				for w, p := range row.WindowPct {
					row.WindowPctPerAccepted[w] = p / a
				}
			}
		}
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BillingModel != out[j].BillingModel {
			return out[i].BillingModel < out[j].BillingModel
		}
		return out[i].Arm < out[j].Arm
	})
	return out, idle
}

// WindowPctConsumed sums positive used-ratio increases per plan window
// across accounts, in percent. A drop is a reset and is skipped. Pure.
func WindowPctConsumed(ps []store.PlanSample) map[string]float64 {
	by := map[[2]string][]store.PlanSample{}
	for _, p := range ps {
		k := [2]string{firstNonEmpty(p.AccountID, p.Source), p.Window}
		by[k] = append(by[k], p)
	}
	out := map[string]float64{}
	for k, ss := range by {
		sort.Slice(ss, func(i, j int) bool { return ss[i].Time.Before(ss[j].Time) })
		for i := 1; i < len(ss); i++ {
			if d := ss[i].UsedRatio - ss[i-1].UsedRatio; d > 0 {
				out[k[1]] += 100 * d
			}
		}
	}
	return out
}

// EfficiencyReport is the efficiency view.
type EfficiencyReport struct {
	Since time.Time       `json:"since"`
	Now   time.Time       `json:"now"`
	Rows  []EfficiencyRow `json:"rows"`
	Idle  IdleCompute     `json:"idle"`
	// Work is the colony's total useful work in the period, attributed or
	// not.
	Work Work `json:"work"`
}

// Efficiency computes the efficiency view over [now-window, now].
func (s *Service) Efficiency(ctx context.Context, now time.Time, window time.Duration) (EfficiencyReport, error) {
	if window <= 0 {
		window = s.cfg().Efficiency.Window.Duration
	}
	since := now.Add(-window)
	rep := EfficiencyReport{Since: since, Now: now, Rows: []EfficiencyRow{}}
	rows, err := s.Store.EffectiveLedger(ctx, store.LedgerFilter{From: since, To: now})
	if err != nil {
		return rep, err
	}
	ids := map[string]bool{}
	for _, r := range rows {
		if r.RunID != "" {
			ids[r.RunID] = true
		}
	}
	workByRun := map[string]Work{}
	props, err := s.Store.LigusProposals(ctx, store.LigusFilter{})
	if err != nil {
		return rep, err
	}
	in := func(t time.Time) bool { return !t.IsZero() && !t.Before(since) && !t.After(now) }
	for _, p := range props {
		w := workByRun[p.RunID]
		if (p.Status == "approved" || p.Status == "applied") && in(p.DecidedAt) {
			w.Accepted++
			rep.Work.Accepted++
		}
		if in(p.AppliedAt) {
			w.Lines += p.DiffAdded + p.DiffRemoved
			rep.Work.Lines += p.DiffAdded + p.DiffRemoved
		}
		workByRun[p.RunID] = w
		ids[p.RunID] = true
	}
	wfs, err := s.Store.LigusWorkflowRuns(ctx, store.LigusFilter{Since: since.Add(-7 * 24 * time.Hour)})
	if err != nil {
		return rep, err
	}
	for _, wf := range wfs {
		stages, err := s.Store.LigusStageRuns(ctx, wf.ID)
		if err != nil {
			return rep, err
		}
		for _, st := range stages {
			if st.Kind != "agent" || st.Status != "succeeded" || !in(st.EndedAt) {
				continue
			}
			run := firstNonEmpty(st.TurnRunID, st.RunID)
			w := workByRun[run]
			w.Stages++
			workByRun[run] = w
			ids[run] = true
			rep.Work.Stages++
		}
	}
	delete(ids, "")
	idx, err := s.Store.RunIndex(ctx, sortedKeys(ids))
	if err != nil {
		return rep, err
	}
	rootOf := map[string]string{}
	for id, r := range idx {
		rootOf[id] = firstNonEmpty(r.RootID, id)
	}
	work := map[string]Work{}
	for run, w := range workByRun {
		rt := firstNonEmpty(rootOf[run], run)
		x := work[rt]
		x.Accepted += w.Accepted
		x.Stages += w.Stages
		x.Lines += w.Lines
		work[rt] = x
	}
	armByRun, err := s.Store.RunAttrValues(ctx, AttrExperimentArm, since.Add(-7*24*time.Hour))
	if err != nil {
		return rep, err
	}
	armOf := map[string]string{}
	for run, arm := range armByRun {
		armOf[firstNonEmpty(rootOf[run], run)] = arm
	}
	ps, err := s.Store.PlanSamples(ctx, since, now.Add(time.Nanosecond))
	if err != nil {
		return rep, err
	}
	rep.Rows, rep.Idle = Efficiency(EfficiencyInput{Rows: rows, RootOf: rootOf, ArmOf: armOf, Work: work,
		WindowPct: WindowPctConsumed(ps)})
	return rep, nil
}

func (s *Service) efficiencySamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Efficiency(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, r := range rep.Rows {
		if r.Accepted == 0 {
			continue
		}
		out = append(out, metrics.Sample{Name: "swarmwatch_efficiency_usd_per_accepted", Value: r.USDPerAccepted,
			Labels: []string{r.BillingModel, r.Arm}})
		if r.KWhPerAccepted > 0 {
			out = append(out, metrics.Sample{Name: "swarmwatch_efficiency_kwh_per_accepted", Value: r.KWhPerAccepted,
				Labels: []string{r.Arm}})
		}
		for w, p := range r.WindowPctPerAccepted {
			out = append(out, metrics.Sample{Name: "swarmwatch_efficiency_window_pct_per_accepted", Value: p, Labels: []string{w}})
		}
	}
	out = append(out, metrics.Sample{Name: "swarmwatch_compute_idle_share", Value: rep.Idle.Share})
	return out, nil
}
