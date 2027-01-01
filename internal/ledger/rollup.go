package ledger

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Group-by dimensions for roll-ups (DESIGN.md §8.4: turn → run → root →
// agent → billing model → billing account, plus cost centre and friends).
const (
	ByTurn           = "turn"
	ByRun            = "run"
	ByRoot           = "root"
	ByAgent          = "agent"
	ByModel          = "model"
	ByRuntime        = "runtime"
	BySession        = "session"
	ByBillingModel   = "billing_model"
	ByBillingAccount = "billing_account"
	ByCostCenter     = "cost_center"
	ByHost           = "host"
	ByDay            = "day"
)

// Dimensions lists the valid group-by keys.
var Dimensions = []string{ByTurn, ByRun, ByRoot, ByAgent, ByModel, ByRuntime, BySession, ByBillingModel,
	ByBillingAccount, ByCostCenter, ByHost, ByDay}

// idleDims are the dimensions an idle-bucket row has a value for; when
// grouping only by these, idle rows are grouped like any other.
var idleDims = map[string]bool{ByBillingModel: true, ByBillingAccount: true, ByCostCenter: true, ByHost: true, ByDay: true}

// Query selects and groups ledger rows.
type Query struct {
	GroupBy      []string
	From, To     time.Time // [From, To); zero To = now
	BillingModel model.BillingModel
	Account      string // billing-account id or label
}

// Totals are the figures for one group. Spend is what was (or will be)
// paid: metered + compute + amortised subscription. APIEquivalentUSD is the
// list value of subscription usage — labelled separately and never added
// to spend (DESIGN.md §8.2).
type Totals struct {
	SpendUSD                 float64            `json:"spend_usd"`
	MeteredUSD               float64            `json:"metered_usd"`
	ComputeUSD               float64            `json:"compute_usd"`
	SubscriptionEffectiveUSD float64            `json:"subscription_effective_usd"`
	APIEquivalentUSD         float64            `json:"api_equivalent_usd"`
	RuntimeEstimateUSD       float64            `json:"runtime_estimate_usd"`
	PricedUSD                float64            `json:"priced_usd"`         // our price for the calls that have a runtime estimate
	EstimateDeltaUSD         float64            `json:"estimate_delta_usd"` // PricedUSD − RuntimeEstimateUSD
	KWh                      float64            `json:"kwh"`
	Calls                    int                `json:"calls"`
	UnpricedCalls            int                `json:"unpriced_calls"`
	Tokens                   model.Usage        `json:"tokens"`
	PlanUnits                map[string]float64 `json:"plan_units,omitempty"`
}

func (t *Totals) add(o Totals) {
	t.SpendUSD += o.SpendUSD
	t.MeteredUSD += o.MeteredUSD
	t.ComputeUSD += o.ComputeUSD
	t.SubscriptionEffectiveUSD += o.SubscriptionEffectiveUSD
	t.APIEquivalentUSD += o.APIEquivalentUSD
	t.RuntimeEstimateUSD += o.RuntimeEstimateUSD
	t.PricedUSD += o.PricedUSD
	t.EstimateDeltaUSD += o.EstimateDeltaUSD
	t.KWh += o.KWh
	t.Calls += o.Calls
	t.UnpricedCalls += o.UnpricedCalls
	t.Tokens.Add(o.Tokens)
	for k, v := range o.PlanUnits {
		if t.PlanUnits == nil {
			t.PlanUnits = map[string]float64{}
		}
		t.PlanUnits[k] += v
	}
}

// Group is one roll-up row.
type Group struct {
	Key map[string]string `json:"key"`
	Totals
}

// IdleBucket is a host's unattributed energy in the range.
type IdleBucket struct {
	Host string  `json:"host"`
	KWh  float64 `json:"kwh"`
	USD  float64 `json:"usd"`
}

// Subscription summarises one plan-backed account in the range: the
// amortised plan price, how much of it was allocated to usage, and the
// list value of that usage ("is my subscription worth it?").
type Subscription struct {
	AccountID        string  `json:"account_id"`
	Account          string  `json:"account"` // label, or the ba_ id when unlabelled
	Plan             string  `json:"plan"`
	AmortisedUSD     float64 `json:"amortised_usd"`
	AllocatedUSD     float64 `json:"allocated_usd"`
	UnallocatedUSD   float64 `json:"unallocated_usd"`
	APIEquivalentUSD float64 `json:"api_equivalent_usd"`
	// ValueRatio = APIEquivalentUSD / AmortisedUSD (> 1: the plan pays).
	ValueRatio float64 `json:"value_ratio,omitempty"`
	// AllocationUnit is what usage shares were measured in.
	AllocationUnit string `json:"allocation_unit"`
}

// Report is a cost roll-up.
type Report struct {
	From          time.Time      `json:"from"`
	To            time.Time      `json:"to"`
	GroupBy       []string       `json:"group_by"`
	Groups        []Group        `json:"groups"`
	Totals        Totals         `json:"totals"`
	Idle          []IdleBucket   `json:"idle"`
	Subscriptions []Subscription `json:"subscriptions"`
}

// RollupInput is everything Rollup needs besides the rows.
type RollupInput struct {
	Runs     map[string]model.Run
	Accounts []model.BillingAccount
	Rules    []store.CostCenterRule
	Config   *cost.Config
}

// Rollup groups effective ledger rows. It is pure: the caller loads rows
// overlapping [q.From, q.To) and the referenced runs and accounts.
func Rollup(rows []model.CostRecord, in RollupInput, q Query) (Report, error) {
	for _, d := range q.GroupBy {
		if !validDim(d) {
			return Report{}, fmt.Errorf("unknown group_by %q (valid: %s)", d, strings.Join(Dimensions, ", "))
		}
	}
	accts := accountSet{byID: map[string]model.BillingAccount{}}
	for _, a := range in.Accounts {
		accts.byID[a.ID] = a
	}
	cc := newCostCenters(in.Rules)
	idleGrouped := true
	for _, d := range q.GroupBy {
		if !idleDims[d] {
			idleGrouped = false
		}
	}
	rep := Report{From: q.From, To: q.To, GroupBy: q.GroupBy, Groups: []Group{}, Idle: []IdleBucket{}, Subscriptions: []Subscription{}}
	groups := map[string]*Group{}
	var order []string
	idle := map[string]*IdleBucket{}
	keyOf := func(r model.CostRecord, acct model.BillingAccount) (string, map[string]string) {
		k := make(map[string]string, len(q.GroupBy))
		parts := make([]string, len(q.GroupBy))
		run := in.Runs[r.RunID]
		for i, d := range q.GroupBy {
			var v string
			switch d {
			case ByTurn:
				v = r.TurnID
			case ByRun:
				v = r.RunID
			case ByRoot:
				v = run.RootID
				if v == "" {
					v = r.RunID
				}
			case ByAgent:
				v = firstNonEmpty(run.AgentName, r.AgentName)
			case ByModel:
				if r.Model != "" {
					v = cost.NormaliseModel(r.Model)
				}
			case ByRuntime:
				v = r.Runtime
			case BySession:
				v = r.SessionID
			case ByBillingModel:
				v = string(r.BillingModel)
			case ByBillingAccount:
				if acct.ID != "" {
					v = Display(acct)
				} else {
					v = r.BillingAccountID
				}
			case ByCostCenter:
				v = cc.of(firstNonEmpty(run.AgentName, r.AgentName), r.Host, acct)
			case ByHost:
				v = r.Host
			case ByDay:
				v = r.Start.UTC().Format("2006-01-02")
			}
			k[d], parts[i] = v, v
		}
		return strings.Join(parts, "\x00"), k
	}
	group := func(r model.CostRecord, acct model.BillingAccount) *Group {
		id, k := keyOf(r, acct)
		g, ok := groups[id]
		if !ok {
			g = &Group{Key: k}
			groups[id] = g
			order = append(order, id)
		}
		return g
	}

	// Subscription allocation: per plan-backed account, usage weights.
	type subAcc struct {
		sub   Subscription
		rows  []int
		units bool
	}
	subs := map[string]*subAcc{}

	for i, r := range rows {
		acctID := accts.resolve(r.BillingAccountID)
		acct := accts.byID[acctID]
		if q.BillingModel != "" && r.BillingModel != q.BillingModel {
			continue
		}
		if q.Account != "" && !strings.EqualFold(q.Account, acctID) && !strings.EqualFold(q.Account, acct.Label) {
			continue
		}
		var t Totals
		switch r.BillingModel {
		case model.BillingMetered:
			t.MeteredUSD = r.AmountUSD
			t.SpendUSD = r.AmountUSD
		case model.BillingCompute:
			t.ComputeUSD = r.AmountUSD
			t.SpendUSD = r.AmountUSD
			t.KWh = r.KWh
		case model.BillingSubscription:
			t.APIEquivalentUSD = r.APIEquivUSD
			t.SpendUSD = r.AmountUSD
		}
		if r.Unit == "tokens" {
			t.Calls = 1
			t.Tokens = r.Tokens
			if r.Source == "unpriced" {
				t.UnpricedCalls = 1
			}
			if r.HasEstimate {
				t.RuntimeEstimateUSD = r.RuntimeEstimateUSD
				t.PricedUSD = r.APIEquivUSD
				t.EstimateDeltaUSD = r.APIEquivUSD - r.RuntimeEstimateUSD
			}
		}
		if r.PlanUnit != "" {
			t.PlanUnits = map[string]float64{r.PlanUnit: r.PlanUnits}
		}
		if r.Bucket == model.BucketIdle {
			ib := idle[r.Host]
			if ib == nil {
				ib = &IdleBucket{Host: r.Host}
				idle[r.Host] = ib
			}
			ib.KWh += r.KWh
			ib.USD += r.AmountUSD
			rep.Totals.add(t)
			if !idleGrouped {
				continue
			}
		} else {
			rep.Totals.add(t)
		}
		group(r, acct).add(t)

		if r.BillingModel == model.BillingSubscription && acct.Plan != "" {
			sa := subs[acctID]
			if sa == nil {
				sa = &subAcc{sub: Subscription{AccountID: acctID, Account: Display(acct), Plan: acct.Plan}}
				subs[acctID] = sa
			}
			sa.rows = append(sa.rows, i)
			sa.sub.APIEquivalentUSD += r.APIEquivUSD
			if r.PlanUnits > 0 {
				sa.units = true
			}
		}
	}

	// Amortise each plan over the range and allocate it to the groups by
	// usage share: plan units (Copilot AI credits) when the account reports
	// them, else API-equivalent value as the proxy for window use.
	from, to := q.From, q.To
	if to.IsZero() {
		to = time.Now()
	}
	// Plans with no usage in the range still cost their amortised price.
	if !q.From.IsZero() && (q.BillingModel == "" || q.BillingModel == model.BillingSubscription) {
		for _, a := range in.Accounts {
			if a.MergedInto != "" || a.Plan == "" || subs[a.ID] != nil ||
				(a.Kind != model.BillingKindSubscriptionPlan && a.Kind != model.BillingKindSeat) {
				continue
			}
			if q.Account != "" && !strings.EqualFold(q.Account, a.ID) && !strings.EqualFold(q.Account, a.Label) {
				continue
			}
			subs[a.ID] = &subAcc{sub: Subscription{AccountID: a.ID, Account: Display(a), Plan: a.Plan}}
		}
	}
	ids := make([]string, 0, len(subs))
	for id := range subs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		sa := subs[id]
		plan, ok := in.Config.Plan(sa.sub.Plan)
		if !ok {
			continue
		}
		f := from
		if f.IsZero() && len(sa.rows) > 0 {
			f, _ = plan.PeriodAt(rows[sa.rows[0]].Start)
		}
		sa.sub.AmortisedUSD = plan.Amortised(f, to)
		sa.sub.AllocationUnit = "api_equivalent_usd"
		if sa.units {
			sa.sub.AllocationUnit = "plan_units"
		}
		var total float64
		w := make([]float64, len(sa.rows))
		for j, ri := range sa.rows {
			if sa.units {
				w[j] = rows[ri].PlanUnits
			} else {
				w[j] = rows[ri].APIEquivUSD
			}
			total += w[j]
		}
		if total > 0 {
			for j, ri := range sa.rows {
				share := sa.sub.AmortisedUSD * w[j] / total
				r := rows[ri]
				g := group(r, accts.byID[id])
				g.SubscriptionEffectiveUSD += share
				g.SpendUSD += share
				sa.sub.AllocatedUSD += share
			}
		}
		sa.sub.UnallocatedUSD = sa.sub.AmortisedUSD - sa.sub.AllocatedUSD
		if sa.sub.AmortisedUSD > 0 {
			sa.sub.ValueRatio = sa.sub.APIEquivalentUSD / sa.sub.AmortisedUSD
		}
		rep.Totals.SubscriptionEffectiveUSD += sa.sub.AmortisedUSD
		rep.Totals.SpendUSD += sa.sub.AmortisedUSD
		rep.Subscriptions = append(rep.Subscriptions, sa.sub)
	}

	for _, id := range order {
		rep.Groups = append(rep.Groups, *groups[id])
	}
	sort.SliceStable(rep.Groups, func(i, j int) bool { return rep.Groups[i].SpendUSD > rep.Groups[j].SpendUSD })
	hosts := make([]string, 0, len(idle))
	for h := range idle {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		rep.Idle = append(rep.Idle, *idle[h])
	}
	return rep, nil
}

func validDim(d string) bool {
	for _, x := range Dimensions {
		if x == d {
			return true
		}
	}
	return false
}

// Report loads rows overlapping the query range plus the runs, accounts
// and cost-centre rules they reference, and rolls them up.
func (w *Writer) Report(ctx context.Context, q Query) (Report, error) {
	return BuildReport(ctx, w.Store, w.Cost, w.Config, q)
}

// BuildReport is Report without a Writer (the API uses it).
func BuildReport(ctx context.Context, st store.Store, cs store.Cost, cfg *cost.Config, q Query) (Report, error) {
	rows, err := cs.EffectiveLedger(ctx, store.LedgerFilter{From: q.From, To: q.To})
	if err != nil {
		return Report{}, err
	}
	seen := map[string]bool{}
	var ids []string
	for _, r := range rows {
		if r.RunID != "" && !seen[r.RunID] {
			seen[r.RunID] = true
			ids = append(ids, r.RunID)
		}
	}
	runs, err := cs.RunIndex(ctx, ids)
	if err != nil {
		return Report{}, err
	}
	accts, err := st.BillingAccounts(ctx)
	if err != nil {
		return Report{}, err
	}
	rules, err := cs.CostCenterRules(ctx)
	if err != nil {
		return Report{}, err
	}
	return Rollup(rows, RollupInput{Runs: runs, Accounts: accts, Rules: rules, Config: cfg}, q)
}
