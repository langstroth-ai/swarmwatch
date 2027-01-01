package colony

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Slack gauge (bee-inspired-design §17). Bee space: a gap too small gets
// sealed with propolis, too large gets filled with burr comb. Headroom is
// amber both ways: too little and interactive turns queue behind batch work;
// too much and idle capacity costs energy (or invites busywork).
//
//	endpoint  mean free share of slots over the window (llama.cpp slots_busy/slots_total; vLLM 1 - KV cache usage)
//	host      idle share of its compute energy over the window, with the idle cost (ledger idle bucket)
//	plan      projected unused share of a plan window at its reset, at the current burn (stores forecast)

// Slack statuses.
const (
	SlackTight = "tight"
	SlackRight = "right"
	SlackLoose = "loose"
)

// Slack is one headroom gauge.
type Slack struct {
	Kind     string  `json:"kind"` // endpoint | host | plan
	Name     string  `json:"name"`
	Headroom float64 `json:"headroom"` // 0-1
	Low      float64 `json:"low"`
	High     float64 `json:"high"`
	Status   string  `json:"status"` // tight | right | loose
	// IdleCostUSD is what the oversized gap cost (hosts).
	IdleCostUSD float64 `json:"idle_cost_usd,omitempty"`
	Samples     int     `json:"samples,omitempty"`
}

func slackStatus(h, low, high float64) string {
	switch {
	case h < low:
		return SlackTight
	case h > high:
		return SlackLoose
	}
	return SlackRight
}

// EndpointSlack averages free-slot share per endpoint from raw points.
// Pure.
func EndpointSlack(pts []model.MetricPoint) map[string][2]float64 {
	type pair struct{ busy, total float64 }
	snap := map[[2]string]*pair{} // endpoint, time
	kv := map[string][]float64{}
	for _, p := range pts {
		ep := p.Labels["endpoint"]
		if ep == "" {
			continue
		}
		switch p.Name {
		case LlamaSlotsBusy, LlamaSlotsTotal:
			k := [2]string{ep, p.Time.Format(time.RFC3339Nano)}
			if snap[k] == nil {
				snap[k] = &pair{busy: -1, total: -1}
			}
			if p.Name == LlamaSlotsBusy {
				snap[k].busy = p.Value
			} else {
				snap[k].total = p.Value
			}
		case vllmKV:
			kv[ep] = append(kv[ep], 1-p.Value)
		}
	}
	free := map[string][]float64{}
	for k, s := range snap {
		if s.busy >= 0 && s.total > 0 {
			free[k[0]] = append(free[k[0]], 1-s.busy/s.total)
		}
	}
	for ep, xs := range kv {
		if _, ok := free[ep]; !ok {
			free[ep] = xs
		}
	}
	out := map[string][2]float64{}
	for ep, xs := range free {
		sum := 0.0
		for _, x := range xs {
			sum += x
		}
		out[ep] = [2]float64{sum / float64(len(xs)), float64(len(xs))}
	}
	return out
}

// Metric names the slack gauge reads.
const (
	LlamaSlotsBusy  = "llamacpp:slots_busy"
	LlamaSlotsTotal = "llamacpp:slots_total"
	vllmKV          = "vllm:kv_cache_usage_perc"
)

// SlackReport is the slack view.
type SlackReport struct {
	Since time.Time `json:"since"`
	Now   time.Time `json:"now"`
	Gauge []Slack   `json:"gauges"`
}

// Slack computes headroom gauges over [now-window, now].
func (s *Service) Slack(ctx context.Context, now time.Time, window time.Duration) (SlackReport, error) {
	c := s.cfg().Slack
	if window <= 0 {
		window = c.Window.Duration
	}
	since := now.Add(-window)
	rep := SlackReport{Since: since, Now: now, Gauge: []Slack{}}
	pts, err := s.Store.MetricPointsBetween(ctx, []string{LlamaSlotsBusy, LlamaSlotsTotal, vllmKV}, since, now)
	if err != nil {
		return rep, err
	}
	eps := EndpointSlack(pts)
	for _, ep := range sortedKeys(eps) {
		h := eps[ep][0]
		rep.Gauge = append(rep.Gauge, Slack{Kind: "endpoint", Name: ep, Headroom: h, Low: c.Low, High: c.High,
			Status: slackStatus(h, c.Low, c.High), Samples: int(eps[ep][1])})
	}
	rows, err := s.Store.EffectiveLedger(ctx, store.LedgerFilter{From: since, To: now, BillingModel: model.BillingCompute})
	if err != nil {
		return rep, err
	}
	type hk struct{ idle, total, idleUSD float64 }
	hosts := map[string]*hk{}
	for _, r := range rows {
		if r.Host == "" {
			continue
		}
		x := hosts[r.Host]
		if x == nil {
			x = &hk{}
			hosts[r.Host] = x
		}
		x.total += r.KWh
		if r.Bucket == model.BucketIdle {
			x.idle += r.KWh
			x.idleUSD += r.AmountUSD
		}
	}
	for _, h := range sortedKeys(hosts) {
		x := hosts[h]
		if x.total <= 0 {
			continue
		}
		hr := x.idle / x.total
		rep.Gauge = append(rep.Gauge, Slack{Kind: "host", Name: h, Headroom: hr, Low: c.Low, High: c.High,
			Status: slackStatus(hr, c.Low, c.High), IdleCostUSD: x.idleUSD})
	}
	ps, err := s.Store.PlanSamples(ctx, now.Add(-8*24*time.Hour), now.Add(time.Nanosecond))
	if err != nil {
		return rep, err
	}
	for _, st := range PlanStores(ps, now, s.cfg().Stores.Burn.Duration) {
		used := st.Used
		if !st.ResetsAt.IsZero() && st.ResetsAt.After(now) {
			used += st.BurnPerH * st.ResetsAt.Sub(now).Hours()
		}
		hr := 1 - min(1, used)
		rep.Gauge = append(rep.Gauge, Slack{Kind: "plan", Name: st.Name, Headroom: hr, Low: c.PlanLow, High: c.PlanHigh,
			Status: slackStatus(hr, c.PlanLow, c.PlanHigh)})
	}
	sort.SliceStable(rep.Gauge, func(i, j int) bool {
		if rep.Gauge[i].Kind != rep.Gauge[j].Kind {
			return strings.Compare(rep.Gauge[i].Kind, rep.Gauge[j].Kind) < 0
		}
		return rep.Gauge[i].Name < rep.Gauge[j].Name
	})
	return rep, nil
}

func (s *Service) slackSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	rep, err := s.Slack(ctx, now, 0)
	if err != nil {
		return nil, err
	}
	var out []metrics.Sample
	code := map[string]float64{SlackTight: -1, SlackRight: 0, SlackLoose: 1}
	for _, g := range rep.Gauge {
		l := []string{g.Kind, g.Name}
		out = append(out, metrics.Sample{Name: "swarmwatch_slack_headroom_ratio", Value: g.Headroom, Labels: l},
			metrics.Sample{Name: "swarmwatch_slack_status", Value: code[g.Status], Labels: l})
	}
	return out, nil
}
