package ledger

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Throughput gauges used to derive α/β per endpoint (llama.cpp; other
// servers' profiles add theirs).
var throughputMetrics = struct{ prefill, decode []string }{
	prefill: []string{"llamacpp:prompt_tokens_seconds"},
	decode:  []string{"llamacpp:predicted_tokens_seconds"},
}

const defaultMaxGap = 5 * time.Minute

// SettleEnergy settles every complete energy window for every configured
// host, up to now minus the configured lag, and advances each host's
// cursor. A host with no cursor starts one day back.
func (w *Writer) SettleEnergy(ctx context.Context) error {
	if w.Config == nil || len(w.Config.Hosts) == 0 {
		return nil
	}
	win, lag := w.Config.Window()
	limit := w.now().Add(-lag)
	var errs []error
	for _, h := range w.Config.Hosts {
		name := "energy:" + h.Name
		cur, err := w.Cost.LedgerCursor(ctx, name)
		if err != nil {
			return err
		}
		if cur.IsZero() {
			cur = limit.Add(-24 * time.Hour).Truncate(win)
		}
		for !cur.Add(win).After(limit) {
			if _, err := w.SettleHost(ctx, h.Name, cur, cur.Add(win)); err != nil {
				errs = append(errs, fmt.Errorf("%s %s: %w", h.Name, cur.Format(time.RFC3339), err))
				break
			}
			cur = cur.Add(win)
			if err := w.Cost.SetLedgerCursor(ctx, name, cur); err != nil {
				return err
			}
		}
	}
	return errors.Join(errs...)
}

// SettleHost writes (or corrects) the energy rows of one host for window
// [a, b): one compute row per local model call active in the window, and
// the idle bucket. Re-settling a window after late data appends
// corrections only for rows that changed. It returns the attribution.
func (w *Writer) SettleHost(ctx context.Context, hostName string, a, b time.Time) (cost.Attribution, error) {
	h, ok := w.host(hostName)
	if !ok {
		return cost.Attribution{}, fmt.Errorf("unknown host %q", hostName)
	}
	tariff, err := w.Config.Tariffs[h.Tariff].Tariff()
	if err != nil {
		return cost.Attribution{}, err
	}
	maxGap := h.MaxGap.Duration
	if maxGap <= 0 {
		maxGap = defaultMaxGap
	}
	samples, err := w.hostPower(ctx, h, a, b, maxGap)
	if err != nil {
		return cost.Attribution{}, err
	}
	empty := ""
	calls, err := w.Cost.EffectiveLedger(ctx, store.LedgerFilter{
		Host: h.Name, BillingModel: model.BillingCompute, Bucket: &empty, From: a, To: b,
	})
	if err != nil {
		return cost.Attribution{}, err
	}
	byKey := map[string]model.CostRecord{}
	var work []cost.Work
	for _, c := range calls {
		if c.Unit != "tokens" { // energy rows of earlier windows
			continue
		}
		byKey[c.LedgerKey] = c
		work = append(work, cost.Work{
			SubjectID: c.LedgerKey, PromptUncached: c.Tokens.InputTokens, GeneratedTokens: c.Tokens.OutputTokens,
			Start: c.Start, End: c.End,
		})
	}
	weights := cost.SplitWeights{Alpha: h.Alpha, Beta: h.Beta}
	if h.Alpha == 0 && h.Beta == 0 {
		if weights, err = w.measuredWeights(ctx, h, a, b); err != nil {
			return cost.Attribution{}, err
		}
	}
	em := cost.EnergyModel{BaseWatts: h.BaseWatts, PSUEfficiency: h.PSUEfficiency, MaxGap: maxGap}
	if h.WallMeter != nil {
		em = cost.EnergyModel{MaxGap: maxGap}
	}
	att := em.Attribute(samples, tariff, work, cost.AttributeOptions{Weights: weights, SpreadIdle: h.SpreadIdle})

	acct := w.hostAccount(h)
	if acct != "" {
		accts, err := loadAccounts(ctx, w.Store)
		if err != nil {
			return att, err
		}
		acct = accts.resolve(acct)
	}
	src := "energy:" + h.Name + ":tariff=" + h.Tariff
	winTag := a.UTC().Format(time.RFC3339)
	var desired []model.CostRecord
	keys := make([]string, 0, len(att.Busy))
	for k := range att.Busy {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sh, c := att.Busy[k], byKey[k]
		r := model.CostRecord{
			LedgerKey: ledgerKey("energy", h.Name, winTag, k), SubjectKind: "run", SubjectID: c.RunID,
			BillingModel: model.BillingCompute, Quantity: sh.KWh, Unit: "kWh", KWh: sh.KWh, AmountUSD: sh.USD,
			Confidence: c.Confidence, Source: src, Start: a, End: b, BillingAccountID: acct,
			Runtime: c.Runtime, SessionID: c.SessionID, RunID: c.RunID, TurnID: c.TurnID, Model: c.Model,
			AgentName: c.AgentName, Host: h.Name,
		}
		if att.IdleSpread {
			r.Source += ";idle=spread"
		}
		if sh.KWh > 0 {
			r.Rate = sh.USD / sh.KWh
		}
		desired = append(desired, r)
	}
	if !att.IdleSpread {
		r := model.CostRecord{
			LedgerKey: ledgerKey("energy", h.Name, winTag, "idle"), SubjectKind: "host", SubjectID: h.Name,
			BillingModel: model.BillingCompute, Quantity: att.Idle.KWh, Unit: "kWh", KWh: att.Idle.KWh,
			AmountUSD: att.Idle.USD, Confidence: 1, Source: src, Start: a, End: b, BillingAccountID: acct,
			Host: h.Name, Bucket: model.BucketIdle,
		}
		if att.Idle.KWh > 0 {
			r.Rate = att.Idle.USD / att.Idle.KWh
		}
		desired = append(desired, r)
	}
	w.wmu.Lock()
	defer w.wmu.Unlock()
	existing, err := w.Cost.EffectiveLedger(ctx, store.LedgerFilter{Host: h.Name, BillingModel: model.BillingCompute, From: a, To: b})
	if err != nil {
		return att, err
	}
	_, err = w.reconcile(ctx, desired, existing)
	return att, err
}

func (w *Writer) host(name string) (cost.HostConfig, bool) {
	if w.Config == nil {
		return cost.HostConfig{}, false
	}
	for _, h := range w.Config.Hosts {
		if h.Name == name {
			return h, true
		}
	}
	return cost.HostConfig{}, false
}

// hostPower reads the host's power series around [a, b] and returns the
// summed component (or wall-meter) watts clipped to the window.
func (w *Writer) hostPower(ctx context.Context, h cost.HostConfig, a, b time.Time, maxGap time.Duration) ([]cost.PowerSample, error) {
	metrics := h.Power
	if h.WallMeter != nil {
		metrics = []cost.PowerMetric{*h.WallMeter}
	}
	names := make([]string, 0, len(metrics))
	for _, m := range metrics {
		names = append(names, m.Name)
	}
	pts, err := w.Cost.MetricPointsRange(ctx, names, a.Add(-maxGap), b.Add(maxGap+time.Nanosecond))
	if err != nil {
		return nil, err
	}
	series := map[string][]cost.PowerSample{}
	for _, p := range pts {
		for i, m := range metrics {
			if p.Name != m.Name || !m.Matches(p.Labels) {
				continue
			}
			k := fmt.Sprintf("%d|%s", i, labelKey(p.Labels))
			series[k] = append(series[k], cost.PowerSample{Time: p.Time, Watts: p.Value * m.ScaleOr1()})
		}
	}
	keys := make([]string, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	all := make([][]cost.PowerSample, 0, len(keys))
	for _, k := range keys {
		all = append(all, series[k])
	}
	return cost.Clip(cost.SumSeries(all...), a, b, maxGap), nil
}

func labelKey(l map[string]string) string {
	ks := make([]string, 0, len(l))
	for k := range l {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	var sb strings.Builder
	for _, k := range ks {
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(l[k])
		sb.WriteByte(',')
	}
	return sb.String()
}

// measuredWeights derives α/β from the mean prefill and decode throughput
// gauges of the host's endpoints in the window; 1:1 without data.
func (w *Writer) measuredWeights(ctx context.Context, h cost.HostConfig, a, b time.Time) (cost.SplitWeights, error) {
	if len(h.Endpoints) == 0 {
		return cost.SplitWeights{Alpha: 1, Beta: 1}, nil
	}
	names := append(append([]string(nil), throughputMetrics.prefill...), throughputMetrics.decode...)
	pts, err := w.Cost.MetricPointsRange(ctx, names, a, b)
	if err != nil {
		return cost.SplitWeights{}, err
	}
	eps := map[string]bool{}
	for _, e := range h.Endpoints {
		eps[e] = true
	}
	isIn := func(list []string, n string) bool {
		for _, x := range list {
			if x == n {
				return true
			}
		}
		return false
	}
	var pre, dec float64
	var np, nd int
	for _, p := range pts {
		if !eps[p.Labels["endpoint"]] || p.Value <= 0 {
			continue
		}
		switch {
		case isIn(throughputMetrics.prefill, p.Name):
			pre += p.Value
			np++
		case isIn(throughputMetrics.decode, p.Name):
			dec += p.Value
			nd++
		}
	}
	if np == 0 || nd == 0 {
		return cost.SplitWeights{Alpha: 1, Beta: 1}, nil
	}
	return cost.WeightsFromThroughput(pre/float64(np), dec/float64(nd)), nil
}
