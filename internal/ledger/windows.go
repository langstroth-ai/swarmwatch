package ledger

import (
	"context"
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// WindowStatus is one plan window's usage vs limit and its stores/runway
// forecast (bee-inspired-design §15).
type WindowStatus struct {
	AccountID string        `json:"account_id,omitempty"`
	Account   string        `json:"account,omitempty"` // label or ba_ id; empty when not yet attributed
	Plan      string        `json:"plan,omitempty"`
	Window    string        `json:"window"`
	Unit      string        `json:"unit"`
	Used      float64       `json:"used"`
	Limit     float64       `json:"limit"`
	UsedRatio float64       `json:"used_ratio"`
	ResetsAt  time.Time     `json:"resets_at,omitzero"`
	Observed  time.Time     `json:"observed"`
	Source    string        `json:"source"` // statusline | counted
	Forecast  cost.Forecast `json:"forecast"`
}

// PlanWindows reports every plan window seen or configured, as of now:
// reported windows (Claude status line) from samples in the last 8 days,
// counted windows (Copilot AI credits vs allowance) from ledger rows.
func PlanWindows(ctx context.Context, st store.Store, cs store.Cost, cfg *cost.Config, now time.Time) ([]WindowStatus, error) {
	list, err := st.BillingAccounts(ctx)
	if err != nil {
		return nil, err
	}
	accts := accountSet{byID: map[string]model.BillingAccount{}}
	for _, a := range list {
		accts.byID[a.ID] = a
	}
	out := []WindowStatus{}

	// Reported windows.
	samples, err := cs.PlanSamples(ctx, now.Add(-8*24*time.Hour), time.Time{})
	if err != nil {
		return nil, err
	}
	sessAcct := map[string]string{}
	resolveSession := func(rt, sess string) (string, error) {
		k := rt + "\x00" + sess
		if v, ok := sessAcct[k]; ok {
			return v, nil
		}
		rows, err := cs.EffectiveLedger(ctx, store.LedgerFilter{Runtime: rt, SessionID: sess})
		if err != nil {
			return "", err
		}
		v := ""
		for _, r := range rows {
			if r.BillingAccountID != "" {
				v = r.BillingAccountID
				break
			}
		}
		sessAcct[k] = v
		return v, nil
	}
	type wk struct{ acct, window string }
	series := map[wk][]store.PlanSample{}
	for _, s := range samples {
		id := s.AccountID
		if id == "" && s.SessionID != "" {
			if id, err = resolveSession(s.Runtime, s.SessionID); err != nil {
				return nil, err
			}
		}
		k := wk{accts.resolve(id), s.Window}
		series[k] = append(series[k], s)
	}
	keys := make([]wk, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].acct != keys[j].acct {
			return keys[i].acct < keys[j].acct
		}
		return keys[i].window < keys[j].window
	})
	for _, k := range keys {
		ss := series[k]
		last := ss[len(ss)-1]
		if !last.ResetsAt.IsZero() && !last.ResetsAt.After(now) {
			continue // the window has reset since; no current reading
		}
		var pts []cost.UsagePoint
		for _, s := range ss {
			if s.ResetsAt.Equal(last.ResetsAt) {
				pts = append(pts, cost.UsagePoint{Time: s.Time, UsedRatio: s.UsedRatio})
			}
		}
		a := accts.byID[k.acct]
		st := WindowStatus{
			AccountID: k.acct, Plan: a.Plan, Window: k.window, Unit: cost.UnitPercent,
			Used: last.UsedRatio * 100, Limit: 100, UsedRatio: last.UsedRatio, ResetsAt: last.ResetsAt,
			Observed: last.Time, Source: last.Source, Forecast: cost.Runway(pts, last.ResetsAt, now),
		}
		if k.acct != "" {
			st.Account = Display(a)
		}
		out = append(out, st)
	}

	// Counted windows.
	if cfg == nil {
		return out, nil
	}
	for _, a := range list {
		if a.MergedInto != "" || a.Plan == "" {
			continue
		}
		plan, ok := cfg.Plan(a.Plan)
		if !ok {
			continue
		}
		for _, win := range plan.Windows {
			if win.Unit == cost.UnitPercent {
				continue
			}
			start, end := plan.PeriodAt(now)
			if win.Length.Duration > 0 {
				start, end = now.Add(-win.Length.Duration), time.Time{}
			}
			rows, err := cs.EffectiveLedger(ctx, store.LedgerFilter{From: start, To: now.Add(time.Nanosecond)})
			if err != nil {
				return nil, err
			}
			var used float64
			var pts []cost.UsagePoint
			sort.Slice(rows, func(i, j int) bool { return rows[i].Start.Before(rows[j].Start) })
			for _, r := range rows {
				if accts.resolve(r.BillingAccountID) != a.ID || r.PlanUnit != win.Unit || r.Start.Before(start) {
					continue
				}
				used += r.PlanUnits
				pts = append(pts, cost.UsagePoint{Time: r.Start, UsedRatio: used / win.Limit})
			}
			st := WindowStatus{
				AccountID: a.ID, Account: Display(a), Plan: a.Plan, Window: win.Name, Unit: win.Unit,
				Used: used, Limit: win.Limit, UsedRatio: used / win.Limit, ResetsAt: end, Observed: now,
				Source: "counted", Forecast: cost.Runway(pts, end, now),
			}
			out = append(out, st)
		}
	}
	return out, nil
}
