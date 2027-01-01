// Package alert is swarmwatch's basic rule engine (DESIGN.md §10, PLAN.md
// WS6): rules evaluated against the store on a ticker, a pending → firing →
// resolved lifecycle with a per-rule "for" duration, notifications by
// webhook and ntfy, and an export of the same rules as a Prometheus rule
// file for people who route alerts through Alertmanager.
package alert

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Rule kinds.
const (
	// KindTurnRate fires per agent when the share of its turns with one of
	// Outcomes over Window reaches Threshold (at least MinTurns turns).
	KindTurnRate = "turn_rate"
	// KindStall fires per run the assembler marked stalled for longer than
	// After (the reason comes with the stall, PLAN.md WS2).
	KindStall = "stall"
	// KindTreeShape fires per active run tree whose Shape ("depth" or
	// "fanout") exceeds Threshold: a runaway swarm.
	KindTreeShape = "tree_shape"
	// KindMetric compares the latest sample of each series of a raw metric
	// (scraped or OTLP; Match filters labels) with Threshold using Op.
	KindMetric = "metric"
	// KindDailySpend fires when the ledger since local midnight (all billing
	// models, or BillingModel) exceeds Threshold USD.
	KindDailySpend = "daily_spend"
	// KindInferenceDrop fires per endpoint when an inference-health ratio
	// (Signal: prefix_cache_hit_ratio or spec_decode_acceptance) over the
	// last Window falls below (1 - Drop) × its value over the Baseline
	// window before that.
	KindInferenceDrop = "inference_drop"
	// KindPlanWindow fires per subscription plan window whose used ratio
	// reaches Threshold, or, with Forecast, whose forecast says it runs out
	// before it resets. It reads the cost engine's plan windows (WS3).
	KindPlanWindow = "plan_window"
)

// Severities.
const (
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Duration is a time.Duration that reads and writes as "5m".
type Duration struct{ time.Duration }

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	d.Duration = v
	return err
}

// Rule is one alert rule. Fields not used by its kind are ignored.
type Rule struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Severity  string   `json:"severity,omitempty"` // default warning
	For       Duration `json:"for,omitzero"`       // condition must hold this long before firing
	Threshold float64  `json:"threshold"`
	Disabled  bool     `json:"disabled,omitempty"`

	Outcomes []string `json:"outcomes,omitempty"`  // turn_rate
	Window   Duration `json:"window,omitzero"`     // turn_rate, inference_drop
	MinTurns int      `json:"min_turns,omitempty"` // turn_rate

	After Duration `json:"after,omitzero"` // stall

	Shape string `json:"shape,omitempty"` // tree_shape: depth | fanout

	Metric  string            `json:"metric,omitempty"`  // metric
	Runtime string            `json:"runtime,omitempty"` // metric: source filter
	Op      string            `json:"op,omitempty"`      // metric: > >= < <= == !=
	Match   map[string]string `json:"match,omitempty"`   // metric: label filter

	BillingModel string `json:"billing_model,omitempty"` // daily_spend

	Forecast bool `json:"forecast,omitempty"` // plan_window: fire on exhausts-before-reset

	Signal   string   `json:"signal,omitempty"`  // inference_drop
	Baseline Duration `json:"baseline,omitzero"` // inference_drop
	Drop     float64  `json:"drop,omitempty"`    // inference_drop, fraction 0-1
	// MinVolume (inference_drop) is the fewest tokens behind the ratio in
	// each window (drafted tokens for spec_decode_acceptance, prompt tokens
	// for prefix_cache_hit_ratio) for it to count; a nearly idle endpoint's
	// one or two requests are noise, not a drop. 0 means no minimum.
	MinVolume float64 `json:"min_volume,omitempty"`

	ColonyParams // colony rule kinds (colony.go)
}

func (r Rule) severity() string {
	if r.Severity == "" {
		return SeverityWarning
	}
	return r.Severity
}

// Validate checks a rule.
func (r Rule) Validate() error {
	if r.Name == "" {
		return errors.New("rule without a name")
	}
	bad := func(msg string) error { return fmt.Errorf("rule %s: %s", r.Name, msg) }
	switch r.Kind {
	case KindTurnRate:
		if len(r.Outcomes) == 0 || r.Window.Duration <= 0 {
			return bad("turn_rate needs outcomes and window")
		}
	case KindStall:
		if r.After.Duration <= 0 {
			return bad("stall needs after")
		}
	case KindTreeShape:
		if r.Shape != "depth" && r.Shape != "fanout" {
			return bad(`tree_shape needs shape "depth" or "fanout"`)
		}
	case KindMetric:
		if r.Metric == "" {
			return bad("metric needs metric")
		}
		if _, ok := ops[r.Op]; !ok {
			return bad("metric needs op (> >= < <= == !=)")
		}
	case KindDailySpend:
	case KindPlanWindow:
		if !r.Forecast && (r.Threshold <= 0 || r.Threshold > 1) {
			return bad("plan_window needs a threshold in (0,1] or forecast")
		}
	case KindInferenceDrop:
		if r.Signal != "prefix_cache_hit_ratio" && r.Signal != "spec_decode_acceptance" {
			return bad("inference_drop signal must be prefix_cache_hit_ratio or spec_decode_acceptance")
		}
		if r.Window.Duration <= 0 || r.Baseline.Duration <= 0 || r.Drop <= 0 || r.Drop >= 1 {
			return bad("inference_drop needs window, baseline and drop in (0,1)")
		}
		if r.MinVolume < 0 {
			return bad("inference_drop min_volume must not be negative")
		}
	default:
		v, ok := colonyKinds[r.Kind]
		if !ok {
			return bad("unknown kind " + r.Kind)
		}
		if msg := v(r); msg != "" {
			return bad(msg)
		}
	}
	if s := r.severity(); s != SeverityWarning && s != SeverityCritical {
		return bad("severity must be warning or critical")
	}
	return nil
}

var ops = map[string]func(a, b float64) bool{
	">":  func(a, b float64) bool { return a > b },
	">=": func(a, b float64) bool { return a >= b },
	"<":  func(a, b float64) bool { return a < b },
	"<=": func(a, b float64) bool { return a <= b },
	"==": func(a, b float64) bool { return a == b },
	"!=": func(a, b float64) bool { return a != b },
}

func dur(d time.Duration) Duration { return Duration{d} }

// DefaultRules is the built-in rule set (DESIGN.md §10). Thresholds are
// conservative starting points; a config file replaces them.
func DefaultRules() []Rule {
	return []Rule{
		{Name: "agent-error-rate", Kind: KindTurnRate, Outcomes: []string{"error"}, Window: dur(time.Hour), MinTurns: 8, Threshold: 0.25},
		{Name: "agent-empty-rate", Kind: KindTurnRate, Outcomes: []string{"empty"}, Window: dur(time.Hour), MinTurns: 8, Threshold: 0.25},
		{Name: "run-stalled", Kind: KindStall, After: dur(30 * time.Minute)},
		{Name: "runaway-fanout", Kind: KindTreeShape, Shape: "fanout", Threshold: 20},
		{Name: "runaway-depth", Kind: KindTreeShape, Shape: "depth", Threshold: 6},
		// Plan windows come from the cost engine (WS3); idle until it is wired.
		{Name: "plan-window-80", Kind: KindPlanWindow, Threshold: 0.8},
		{Name: "plan-window-95", Kind: KindPlanWindow, Threshold: 0.95, Severity: SeverityCritical},
		{Name: "plan-window-exhaustion", Kind: KindPlanWindow, Forecast: true},
		{Name: "daily-spend", Kind: KindDailySpend, Threshold: 25},
		{Name: "target-down", Kind: KindMetric, Metric: "up", Op: "<", Threshold: 1, For: dur(2 * time.Minute), Severity: SeverityCritical},
		{Name: "kv-cache-full", Kind: KindMetric, Metric: "vllm:kv_cache_usage_perc", Op: ">", Threshold: 0.95, For: dur(5 * time.Minute)},
		{Name: "prefix-cache-drop", Kind: KindInferenceDrop, Signal: "prefix_cache_hit_ratio", Window: dur(15 * time.Minute),
			Baseline: dur(2 * time.Hour), Drop: 0.5, MinVolume: 20000},
		{Name: "spec-acceptance-drop", Kind: KindInferenceDrop, Signal: "spec_decode_acceptance", Window: dur(15 * time.Minute),
			Baseline: dur(2 * time.Hour), Drop: 0.3, MinVolume: 2000},
		// Colony rules (colony.go); idle until the colony views are wired.
		{Name: "handoff-bottleneck", Kind: KindBottleneck, Window: dur(time.Hour), Threshold: 0.5, For: dur(10 * time.Minute),
			ColonyParams: ColonyParams{MinQueued: 3}},
		{Name: "no-reviewers", Kind: KindRoleMix, Window: dur(24 * time.Hour), ColonyParams: ColonyParams{Check: "no_reviewers", MinQueued: 3}},
		{Name: "single-agent", Kind: KindRoleMix, Window: dur(7 * 24 * time.Hour), Threshold: 0.9, MinTurns: 20,
			ColonyParams: ColonyParams{Check: "single_agent"}},
		{Name: "coordinator-lease-lapsed", Kind: KindQueenright, Window: dur(time.Hour), For: dur(time.Minute), Severity: SeverityCritical,
			ColonyParams: ColonyParams{Check: "lease"}},
		{Name: "nestmate-rejects", Kind: KindGuard, Window: dur(time.Hour), Threshold: 0.2, MinTurns: 5},
		{Name: "band-excursion", Kind: KindBand, Window: dur(24 * time.Hour), For: dur(15 * time.Minute),
			ColonyParams: ColonyParams{Check: "excursion"}},
		{Name: "budget-runs-out", Kind: KindStores, For: dur(30 * time.Minute)}, // idle until a monthly budget is configured
		{Name: "past-the-patch", Kind: KindMarginal, Window: dur(24 * time.Hour), Threshold: 1, For: dur(10 * time.Minute)},
		{Name: "host-unbound", Kind: KindDrift, Window: dur(time.Hour), ColonyParams: ColonyParams{Check: "unbound_host"}},
		{Name: "coordinator-split-brain", Kind: KindQueenright, Window: dur(time.Hour), Severity: SeverityCritical,
			ColonyParams: ColonyParams{Check: "split_brain"}},
	}
}

// Config is the alerting config file: rules (replacing the defaults when
// present) and notifiers.
type Config struct {
	Rules     []Rule   `json:"rules,omitempty"`
	Webhooks  []string `json:"webhooks,omitempty"`
	Ntfy      []string `json:"ntfy,omitempty"` // topic URLs, e.g. https://ntfy.example/alerts
	NtfyToken string   `json:"ntfy_token,omitempty"`
}

// LoadConfig reads a JSON config file. An empty path returns the defaults.
func LoadConfig(path string) (Config, error) {
	if path == "" {
		return Config{Rules: DefaultRules()}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if c.Rules == nil {
		c.Rules = DefaultRules()
	}
	seen := map[string]bool{}
	for _, r := range c.Rules {
		if err := r.Validate(); err != nil {
			return Config{}, err
		}
		if seen[r.Name] {
			return Config{}, fmt.Errorf("duplicate rule %s", r.Name)
		}
		seen[r.Name] = true
	}
	return c, nil
}
