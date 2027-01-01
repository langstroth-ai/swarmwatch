package colony

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Winter stores (bee-inspired-design §15): at the current burn, when does
// each plan window or the monthly budget run out, and does that land
// before it refills? The beekeeper hefts the box in autumn; this is the
// forecast tile of the inspection view.
//
// Plan windows: burn is the used-ratio increase per hour over the last
// Stores.Burn (default 1h) of plan samples (a drop is a reset); runs out at
// now + (1 - used) / burn. Monthly budget (Stores.MonthlyBudgetUSD, off when
// 0): burn is ledger spend per hour over the last Stores.BudgetBurn
// (default 7d); runs out at now + (budget - month to date) / burn; refills
// at the next local month start.

// Stock is one forecast: a plan window or the monthly budget.
type Stock struct {
	Kind      string    `json:"kind"` // plan_window | monthly_budget
	Name      string    `json:"name"` // account/window or "budget"
	Used      float64   `json:"used"` // ratio for windows, USD for the budget
	Limit     float64   `json:"limit"`
	BurnPerH  float64   `json:"burn_per_hour"`
	RunsOutAt time.Time `json:"runs_out_at,omitzero"` // zero = not at this burn
	ResetsAt  time.Time `json:"resets_at,omitzero"`
	// BeforeReset is the verdict: at this burn it runs out before it refills.
	BeforeReset bool `json:"runs_out_before_reset"`
	// HoursLeft until it runs out; -1 when it doesn't at this burn.
	HoursLeft float64 `json:"hours_left"`
}

// Forecast fills RunsOutAt, HoursLeft and BeforeReset. Pure.
func (s Stock) Forecast(now time.Time) Stock {
	s.HoursLeft = -1
	left := s.Limit - s.Used
	switch {
	case left <= 0:
		s.RunsOutAt, s.HoursLeft = now, 0
	case s.BurnPerH > 0:
		h := left / s.BurnPerH
		s.HoursLeft = h
		s.RunsOutAt = now.Add(time.Duration(h * float64(time.Hour)))
	}
	s.BeforeReset = !s.RunsOutAt.IsZero() && (s.ResetsAt.IsZero() || s.RunsOutAt.Before(s.ResetsAt))
	return s
}

// PlanStores forecasts each (account, window) from plan samples. Pure.
func PlanStores(ps []store.PlanSample, now time.Time, burnOver time.Duration) []Stock {
	by := map[[2]string][]store.PlanSample{}
	for _, p := range ps {
		if p.Time.After(now) {
			continue
		}
		k := [2]string{firstNonEmpty(p.AccountID, p.Source), p.Window}
		by[k] = append(by[k], p)
	}
	var out []Stock
	for k, ss := range by {
		sort.Slice(ss, func(i, j int) bool { return ss[i].Time.Before(ss[j].Time) })
		last := ss[len(ss)-1]
		var used, hours float64
		for i := 1; i < len(ss); i++ {
			if ss[i].Time.Before(now.Add(-burnOver)) {
				continue
			}
			lo := ss[i-1].Time
			if lo.Before(now.Add(-burnOver)) {
				lo = now.Add(-burnOver)
			}
			if d := ss[i].UsedRatio - ss[i-1].UsedRatio; d > 0 {
				used += d * ss[i].Time.Sub(lo).Hours() / ss[i].Time.Sub(ss[i-1].Time).Hours()
			}
			hours += ss[i].Time.Sub(lo).Hours()
		}
		st := Stock{Kind: "plan_window", Name: k[0] + "/" + k[1], Used: last.UsedRatio, Limit: 1, ResetsAt: last.ResetsAt}
		if hours > 0 {
			st.BurnPerH = used / hours
		}
		out = append(out, st.Forecast(now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// StoresReport is the stores view.
type StoresReport struct {
	Now    time.Time `json:"now"`
	Stores []Stock   `json:"stores"`
	// Engine echoes the cost engine's own plan-window forecast, when wired.
	Engine []metrics.PlanWindow `json:"engine_plan_windows,omitempty"`
}

// Stores computes the forecasts at now.
func (s *Service) Stores(ctx context.Context, now time.Time, _ time.Duration) (StoresReport, error) {
	c := s.cfg()
	rep := StoresReport{Now: now, Stores: []Stock{}}
	ps, err := s.Store.PlanSamples(ctx, now.Add(-8*24*time.Hour), now.Add(time.Nanosecond))
	if err != nil {
		return rep, err
	}
	rep.Stores = append(rep.Stores, PlanStores(ps, now, c.Stores.Burn.Duration)...)
	if b := c.Stores.MonthlyBudgetUSD; b > 0 {
		loc := c.location()
		t := now.In(loc)
		monthStart := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
		from := monthStart
		if w := now.Add(-c.Stores.BudgetBurn.Duration); w.Before(from) {
			from = w
		}
		rows, err := s.Store.EffectiveLedger(ctx, store.LedgerFilter{From: from, To: now})
		if err != nil {
			return rep, err
		}
		var mtd, recent float64
		for _, r := range rows {
			if r.Start.After(now) {
				continue
			}
			if !r.Start.Before(monthStart) {
				mtd += r.AmountUSD
			}
			if !r.Start.Before(now.Add(-c.Stores.BudgetBurn.Duration)) {
				recent += r.AmountUSD
			}
		}
		st := Stock{Kind: "monthly_budget", Name: "budget", Used: mtd, Limit: b, ResetsAt: monthStart.AddDate(0, 1, 0),
			BurnPerH: recent / c.Stores.BudgetBurn.Hours()}
		rep.Stores = append(rep.Stores, st.Forecast(now))
	}
	if s.PlanWindows != nil {
		if rep.Engine, err = s.PlanWindows(ctx); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

func (s *Service) observeStores(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.Stores(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []alert.Observation
	for _, st := range rep.Stores {
		if st.Kind != "monthly_budget" {
			continue // plan windows already have plan-window-exhaustion
		}
		out = append(out, alert.Observation{Labels: map[string]string{"store": st.Name}, Value: st.HoursLeft, Active: st.BeforeReset,
			Summary: fmt.Sprintf("monthly budget: $%.2f of $%.2f spent; at $%.2f/h it runs out %s, before it refills %s", st.Used, st.Limit,
				st.BurnPerH, st.RunsOutAt.Format(time.RFC3339), st.ResetsAt.Format("2006-01-02"))})
	}
	return out, nil
}

func (s *Service) storesSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Stores(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	for _, st := range rep.Stores {
		l := []string{st.Kind, st.Name}
		out = append(out, metrics.Sample{Name: "swarmwatch_stores_hours_left", Value: st.HoursLeft, Labels: l})
		b := 0.0
		if st.BeforeReset {
			b = 1
		}
		out = append(out, metrics.Sample{Name: "swarmwatch_stores_runs_out_before_reset", Value: b, Labels: l})
	}
	return out, nil
}
