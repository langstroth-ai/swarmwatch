package metrics

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Desc describes one exposed metric family.
type Desc struct {
	Name   string
	Help   string
	Type   dto.MetricType
	Labels []string
}

// Catalog is every metric family /metrics can expose. Dashboards and the
// exported Prometheus rules may only reference these (tested).
var Catalog = []Desc{
	{"swarmwatch_build_info", "swarmwatch build; value is always 1.", dto.MetricType_GAUGE, []string{"version"}},
	{"swarmwatch_agent_turns_total", "Agent turns by outcome (unknown = not classified yet).", dto.MetricType_COUNTER, []string{"runtime", "agent", "outcome"}},
	{"swarmwatch_agent_tool_calls_total", "Tool calls made by an agent's runs.", dto.MetricType_COUNTER, []string{"runtime", "agent"}},
	{"swarmwatch_runs", "Runs by status.", dto.MetricType_GAUGE, []string{"runtime", "status"}},
	{"swarmwatch_run_roots_total", "Root runs (run trees) seen.", dto.MetricType_COUNTER, []string{"runtime"}},
	{"swarmwatch_run_tokens_total", "Tokens reported by runtimes, summed over runs.", dto.MetricType_COUNTER, []string{"runtime", "type"}},
	{"swarmwatch_run_cost_estimate_usd_total", "Runtime-reported cost estimates (e.g. Claude Code cost_usd), summed over runs; not the ledger.", dto.MetricType_COUNTER, []string{"runtime"}},
	{"swarmwatch_run_active_trees", "Run trees with activity in the tree window.", dto.MetricType_GAUGE, []string{"runtime"}},
	{"swarmwatch_run_tree_depth_max", "Deepest active run tree (edges from root).", dto.MetricType_GAUGE, []string{"runtime"}},
	{"swarmwatch_run_tree_fanout_max", "Largest fan-out (children of one run) among active trees.", dto.MetricType_GAUGE, []string{"runtime"}},
	{"swarmwatch_run_stalled", "Runs currently marked stalled.", dto.MetricType_GAUGE, []string{"runtime"}},
	{"swarmwatch_run_stalled_seconds_max", "Longest time a currently stalled run has gone without progress.", dto.MetricType_GAUGE, []string{"runtime"}},
	{"swarmwatch_cost_usd_total", "Cost ledger total by billing model (corrections replace the rows they correct).", dto.MetricType_COUNTER, []string{"billing_model"}},
	{"swarmwatch_cost_usd_today", "Cost ledger since local midnight by billing model.", dto.MetricType_GAUGE, []string{"billing_model"}},
	{"swarmwatch_inference_up", "Last scrape of an inference or exporter endpoint succeeded (1) or failed (0).", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_requests_processing", "Requests being processed.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_requests_deferred", "Requests waiting for a slot.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_busy_slots_per_decode", "Average busy slots per decode step.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_prompt_tokens_per_second", "Prefill throughput while busy, over the health window.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_gen_tokens_per_second", "Decode throughput while busy, over the health window.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_prefix_cache_hit_ratio", "Prompt tokens served from the prefix cache, over the health window.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_spec_decode_acceptance", "Speculative decoding: accepted / drafted tokens, over the health window.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_slots", "Slots reported by the server.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_busy_slots", "Slots processing a request.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_inference_context_pressure", "Highest used/n_ctx over slots.", dto.MetricType_GAUGE, []string{"endpoint", "profile"}},
	{"swarmwatch_plan_window_used_ratio", "Share of a subscription plan window used.", dto.MetricType_GAUGE, []string{"plan", "window"}},
	{"swarmwatch_plan_window_exhausts_before_reset", "1 when the forecast says the window runs out before it resets.", dto.MetricType_GAUGE, []string{"plan", "window"}},
	{"swarmwatch_plan_window_resets_at_seconds", "When the plan window resets (unix seconds).", dto.MetricType_GAUGE, []string{"plan", "window"}},
	{"swarmwatch_alerts", "Active alerts by rule, severity and state.", dto.MetricType_GAUGE, []string{"rule", "severity", "state"}},
}

// Names returns the catalog's metric names.
func Names() map[string]bool {
	out := make(map[string]bool, len(Catalog))
	for _, d := range Catalog {
		out[d.Name] = true
	}
	return out
}

type family struct {
	desc    Desc
	samples map[string]*dto.Metric // keyed by joined label values
}

type builder struct {
	fams map[string]*family
}

func newBuilder() *builder {
	b := &builder{fams: map[string]*family{}}
	for _, d := range Catalog {
		b.fams[d.Name] = &family{desc: d, samples: map[string]*dto.Metric{}}
	}
	return b
}

// MaxSeriesPerFamily caps the series of one family. Label values such as
// agent and runtime names come from telemetry, so a sender minting new
// names could otherwise grow /metrics (and the scraping Prometheus)
// without bound; series past the cap fold into one labelled OverflowValue.
const MaxSeriesPerFamily = 1000

// OverflowValue labels the series that collects samples past the cap.
const OverflowValue = "_overflow_"

// maxLabelLen bounds one label value.
const maxLabelLen = 128

// labelValue makes a telemetry string a safe label value: valid UTF-8 (an
// invalid one makes the whole exposition unparseable) and bounded.
func labelValue(v string) string {
	v = strings.ToValidUTF8(v, "\uFFFD")
	if len(v) > maxLabelLen {
		v = strings.ToValidUTF8(v[:maxLabelLen], "")
	}
	return v
}

// key returns the sample key and label values for values, folding a new
// series past the cap into the overflow series.
func (f *family) key(values []string) (string, []string) {
	vs := make([]string, len(values))
	for i, v := range values {
		vs[i] = labelValue(v)
	}
	k := strings.Join(vs, "\xff")
	if _, ok := f.samples[k]; ok || len(f.samples) < MaxSeriesPerFamily {
		return k, vs
	}
	for i := range vs {
		vs[i] = OverflowValue
	}
	return strings.Join(vs, "\xff"), vs
}

// add adds v to the sample with these label values (in catalog order).
func (b *builder) add(name string, v float64, values ...string) {
	b.sample(name, values).add(v)
}

type sampleRef struct{ m *dto.Metric }

func (r sampleRef) add(v float64) {
	if r.m.Counter != nil {
		r.m.Counter.Value = ptr(r.m.Counter.GetValue() + v)
	} else {
		r.m.Gauge.Value = ptr(r.m.Gauge.GetValue() + v)
	}
}

// sample returns the sample with these label values, creating it at zero.
func (b *builder) sample(name string, values []string) sampleRef {
	f := b.fams[name]
	if f == nil || len(values) != len(f.desc.Labels) {
		panic("metrics: bad sample for " + name)
	}
	k, values := f.key(values)
	m, ok := f.samples[k]
	if !ok {
		m = &dto.Metric{}
		for i, l := range f.desc.Labels {
			m.Label = append(m.Label, &dto.LabelPair{Name: ptr(l), Value: ptr(values[i])})
		}
		switch f.desc.Type {
		case dto.MetricType_COUNTER:
			m.Counter = &dto.Counter{Value: ptr(0.0)}
		default:
			m.Gauge = &dto.Gauge{Value: ptr(0.0)}
		}
		f.samples[k] = m
	}
	return sampleRef{m}
}

// set replaces the gauge with these label values.
func (b *builder) set(name string, v float64, values ...string) {
	b.sample(name, values).m.Gauge.Value = ptr(v)
}

// max raises the gauge to v if v is larger.
func (b *builder) max(name string, v float64, values ...string) {
	m := b.sample(name, values).m
	if v > m.Gauge.GetValue() {
		m.Gauge.Value = ptr(v)
	}
}

func (b *builder) families() []*dto.MetricFamily {
	var out []*dto.MetricFamily
	for _, d := range Catalog {
		f := b.fams[d.Name]
		if len(f.samples) == 0 {
			continue
		}
		mf := &dto.MetricFamily{Name: ptr(d.Name), Help: ptr(d.Help), Type: d.Type.Enum()}
		keys := make([]string, 0, len(f.samples))
		for k := range f.samples {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			mf.Metric = append(mf.Metric, f.samples[k])
		}
		out = append(out, mf)
	}
	return out
}

// ptr avoids a direct protobuf dependency for the dto pointer fields.
func ptr[T any](v T) *T { return &v }

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// Families converts a snapshot to metric families.
func Families(s Snapshot, version string) []*dto.MetricFamily {
	b := newBuilder()
	b.set("swarmwatch_build_info", 1, orUnknown(version))
	for _, t := range s.Turns {
		b.add("swarmwatch_agent_turns_total", float64(t.Turns), t.Runtime, orUnknown(t.Agent), orUnknown(string(t.Outcome)))
	}
	for _, r := range s.Runs {
		b.add("swarmwatch_runs", float64(r.Runs), r.Runtime, r.Status)
		b.add("swarmwatch_run_roots_total", float64(r.Roots), r.Runtime)
		if r.ToolCalls > 0 {
			b.add("swarmwatch_agent_tool_calls_total", float64(r.ToolCalls), r.Runtime, orUnknown(r.Agent))
		}
		u := r.Usage
		for _, tt := range []struct {
			typ string
			n   int64
		}{{"input", u.InputTokens}, {"output", u.OutputTokens}, {"cache_read", u.CacheReadTokens},
			{"cache_write", u.CacheWriteTokens}, {"reasoning", u.ReasoningTokens}} {
			if tt.n > 0 {
				b.add("swarmwatch_run_tokens_total", float64(tt.n), r.Runtime, tt.typ)
			}
		}
		if u.CostUSD > 0 {
			b.add("swarmwatch_run_cost_estimate_usd_total", u.CostUSD, r.Runtime)
		}
	}
	for _, t := range s.Trees {
		b.add("swarmwatch_run_active_trees", 1, t.Runtime)
		b.max("swarmwatch_run_tree_depth_max", float64(t.Depth), t.Runtime)
		b.max("swarmwatch_run_tree_fanout_max", float64(t.FanOut), t.Runtime)
	}
	for _, st := range s.Stalled {
		b.add("swarmwatch_run_stalled", 1, st.Run.Runtime)
		b.max("swarmwatch_run_stalled_seconds_max", st.For.Seconds(), st.Run.Runtime)
	}
	for _, c := range s.Cost {
		b.add("swarmwatch_cost_usd_total", c.AmountUSD, string(c.BillingModel))
	}
	for _, bm := range []model.BillingModel{model.BillingMetered, model.BillingSubscription, model.BillingCompute} {
		b.set("swarmwatch_cost_usd_today", 0, string(bm))
	}
	for _, c := range s.CostToday {
		b.add("swarmwatch_cost_usd_today", c.AmountUSD, string(c.BillingModel))
	}
	for _, e := range s.Health {
		if e.Up >= 0 {
			b.set("swarmwatch_inference_up", e.Up, e.Endpoint, e.Profile)
		}
		h := e.Llama
		if h == nil {
			continue
		}
		g := func(name string, v float64) {
			if v >= 0 {
				b.set(name, v, e.Endpoint, e.Profile)
			}
		}
		g("swarmwatch_inference_requests_processing", h.Processing)
		g("swarmwatch_inference_requests_deferred", h.Deferred)
		g("swarmwatch_inference_busy_slots_per_decode", h.BusyPerDecode)
		g("swarmwatch_inference_prompt_tokens_per_second", h.PromptTokPerSec)
		g("swarmwatch_inference_gen_tokens_per_second", h.GenTokPerSec)
		g("swarmwatch_inference_prefix_cache_hit_ratio", h.PrefixCacheRatio)
		g("swarmwatch_inference_spec_decode_acceptance", h.SpecAcceptance)
		g("swarmwatch_inference_context_pressure", h.ContextPressure)
		if h.TotalSlots > 0 {
			g("swarmwatch_inference_slots", float64(h.TotalSlots))
			g("swarmwatch_inference_busy_slots", float64(h.BusySlots))
		}
	}
	for _, p := range s.Plans {
		b.set("swarmwatch_plan_window_used_ratio", p.UsedRatio, p.Plan, p.Window)
		ex := 0.0
		if p.ExhaustsBeforeReset {
			ex = 1
		}
		b.set("swarmwatch_plan_window_exhausts_before_reset", ex, p.Plan, p.Window)
		if !p.ResetsAt.IsZero() {
			b.set("swarmwatch_plan_window_resets_at_seconds", float64(p.ResetsAt.Unix()), p.Plan, p.Window)
		}
	}
	for _, a := range s.Alerts {
		b.add("swarmwatch_alerts", 1, a.Rule, a.Severity, string(a.State))
	}
	b.extra(s.Extra)
	return b.families()
}

// Write renders a snapshot in the Prometheus text format.
func Write(buf *bytes.Buffer, s Snapshot, version string) error {
	enc := expfmt.NewEncoder(buf, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, mf := range Families(s, version) {
		if err := enc.Encode(mf); err != nil {
			return err
		}
	}
	return nil
}

// Handler serves /metrics from src.
func Handler(src Source, cfg Config, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		snap, err := Collect(ctx, src, time.Now(), cfg)
		if err != nil {
			log.Error("metrics collect", "err", err)
			http.Error(w, "collect failed", http.StatusInternalServerError)
			return
		}
		var buf bytes.Buffer
		if err := Write(&buf, snap, cfg.Version); err != nil {
			log.Error("metrics encode", "err", err)
			http.Error(w, "encode failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", string(expfmt.NewFormat(expfmt.TypeTextPlain)))
		_, _ = w.Write(buf.Bytes())
	})
}
