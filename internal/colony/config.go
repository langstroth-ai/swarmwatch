package colony

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
)

// Config tunes the colony views. Every field has a default; a JSON file
// (swarmwatch serve -colony-config) overrides any of them.
type Config struct {
	Tremble TrembleConfig `json:"tremble,omitzero"`
	Dance   DanceConfig   `json:"dance,omitzero"`
	RoleMix WindowConfig  `json:"role_mix,omitzero"` // §6, default window 7d
	// Stigmergy (§8): touches in Window (default 24h); a change within
	// Within (default 30m) of another agent's change to the same file infers
	// an edge.
	Stigmergy StigmergyConfig `json:"stigmergy,omitzero"`
	// Queenright (§9): heartbeats in Window (default 1h); without heartbeats
	// a scope with activity within ActiveWithin (default 30m) is active.
	Queenright QueenrightConfig `json:"queenright,omitzero"`
	// Smoker (§10): the longest a maintenance window may last (default 24h).
	Smoker SmokerConfig `json:"smoker,omitzero"`
	// Guard (§11): decisions in Window (default 24h), trend Bucket (1h).
	Guard BucketConfig `json:"guard,omitzero"`
	// Drift (§11): findings in Window (default 24h) against History
	// before it (default 30d).
	Drift DriftConfig `json:"drift,omitzero"`
	// Homeostasis (§13): bands sampled every Step (default 5m) over Window
	// (default 24h); a metric sample older than Stale (default 10m) is
	// unknown. Bands nil = DefaultBands.
	Homeostasis HomeostasisConfig `json:"homeostasis,omitzero"`
	// Efficiency (§15): useful work and spend over Window (default 7d).
	Efficiency WindowConfig `json:"efficiency,omitzero"`
	// Stores (§15): forecasts of plan windows and the monthly budget.
	Stores StoresConfig `json:"stores,omitzero"`
	// Nuc (§18): occupancy over Window (default 7d) and the thresholds
	// that suggest the next tier.
	Nuc NucConfig `json:"nuc,omitzero"`
	// Decisions (§1): proposal sets opened in Window (default 30d).
	Decisions WindowConfig `json:"decisions,omitzero"`
	// Peril (§4): the dance score of an agent on a route in peril.
	Peril PerilConfig `json:"peril,omitzero"`
	// Hygiene (§12): events over Window (default 7d); an open proposal
	// older than StaleAfter (default 7d) is stale.
	Hygiene HygieneConfig `json:"hygiene,omitzero"`
	// Marginal (§15): runs longer than MinDuration (default 30m) with
	// activity in Window (default 24h); the tail rate is over Tail
	// (default 30m).
	Marginal MarginalConfig `json:"marginal,omitzero"`
	// Slack (§17): headroom over Window (default 1h); tight below Low
	// (0.1), loose above High (0.6); plan windows PlanLow (0.05) and
	// PlanHigh (0.5) of projected unused share at reset.
	Slack SlackConfig `json:"slack,omitzero"`
	// Exploration (§5, E2): routing decisions over Window (default 7d).
	Exploration WindowConfig `json:"exploration,omitzero"`
	// Timezone for "today" (daily spend); default local time.
	Timezone string `json:"timezone,omitempty"`
}

// NucConfig tunes the occupancy view.
type NucConfig struct {
	Window Duration      `json:"window,omitzero"`
	Hub    NucThresholds `json:"hub,omitzero"`  // default 3 hosts, 2 people, 100 turns/h
	Helm   NucThresholds `json:"helm,omitzero"` // default 10 hosts, 5 people, 1000 turns/h
}

// NucThresholds suggest a tier when any one is reached (0 = not checked).
type NucThresholds struct {
	Hosts        int     `json:"hosts,omitempty"`
	Humans       int     `json:"humans,omitempty"`
	TurnsPerHour float64 `json:"turns_per_hour,omitempty"`
}

// HygieneConfig tunes the hygiene panel.
type HygieneConfig struct {
	Window     Duration `json:"window,omitzero"`
	StaleAfter Duration `json:"stale_after,omitzero"`
}

// MarginalConfig tunes marginal value per run.
type MarginalConfig struct {
	Window      Duration `json:"window,omitzero"`
	Tail        Duration `json:"tail,omitzero"`
	MinDuration Duration `json:"min_duration,omitzero"`
}

// SlackConfig tunes the slack gauge.
type SlackConfig struct {
	Window   Duration `json:"window,omitzero"`
	Low      float64  `json:"low,omitempty"`
	High     float64  `json:"high,omitempty"`
	PlanLow  float64  `json:"plan_low,omitempty"`
	PlanHigh float64  `json:"plan_high,omitempty"`
}

// PerilConfig tunes peril stop signals.
type PerilConfig struct {
	// Floor is the dance score held while a route is in peril (default 0).
	Floor float64 `json:"floor,omitempty"`
}

// StoresConfig tunes the stores forecast.
type StoresConfig struct {
	// MonthlyBudgetUSD enables the budget forecast (0 = off).
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd,omitempty"`
	// Burn is how far back plan-window burn is measured (default 1h).
	Burn Duration `json:"burn,omitzero"`
	// BudgetBurn is how far back budget burn is measured (default 7d).
	BudgetBurn Duration `json:"budget_burn,omitzero"`
}

// HomeostasisConfig tunes the bands view.
type HomeostasisConfig struct {
	Window Duration `json:"window,omitzero"`
	Step   Duration `json:"step,omitzero"`
	Stale  Duration `json:"stale,omitzero"`
	Bands  []Band   `json:"bands,omitempty"`
}

func (c Config) location() *time.Location {
	if c.Timezone != "" {
		if l, err := time.LoadLocation(c.Timezone); err == nil {
			return l
		}
	}
	return time.Local
}

// DriftConfig tunes drift detection.
type DriftConfig struct {
	Window  Duration `json:"window,omitzero"`
	History Duration `json:"history,omitzero"`
}

// BucketConfig is a view with a window and a trend bucket.
type BucketConfig struct {
	Window Duration `json:"window,omitzero"`
	Bucket Duration `json:"bucket,omitzero"`
}

// SmokerConfig tunes smoker mode.
type SmokerConfig struct {
	MaxDuration Duration `json:"max_duration,omitzero"`
}

// QueenrightConfig tunes the coordinator view.
type QueenrightConfig struct {
	Window       Duration `json:"window,omitzero"`
	ActiveWithin Duration `json:"active_within,omitzero"`
}

// StigmergyConfig tunes inferred stigmergic edges.
type StigmergyConfig struct {
	Window Duration `json:"window,omitzero"`
	Within Duration `json:"within,omitzero"`
}

// WindowConfig is a view with only a window.
type WindowConfig struct {
	Window Duration `json:"window,omitzero"`
}

// DanceConfig tunes the dance floor (bee-inspired-design §2).
type DanceConfig struct {
	// Window is how far back outcomes count (default 30d).
	Window Duration `json:"window,omitzero"`
	// HalfLife is the decay of an outcome's weight (default 7d).
	HalfLife Duration `json:"half_life,omitzero"`
	// UseCalibratedSelfReports lets self-reports of calibrated cells enter
	// scores while their subject has no measured outcome (default off).
	UseCalibratedSelfReports bool `json:"use_calibrated_self_reports,omitempty"`
	// SelfReportMinN is the outcomes a cell needs to count as calibrated
	// (default calibrate.DefaultMinN, 30).
	SelfReportMinN int `json:"self_report_min_n,omitempty"`
	// SelfReportWeight is a calibrated self-report's weight next to a
	// measured outcome's 1 (default 0.5).
	SelfReportWeight float64 `json:"self_report_weight,omitempty"`
}

// TrembleConfig tunes hand-off wait (bee-inspired-design §3).
type TrembleConfig struct {
	// Window is how far back hand-offs count (default 24h).
	Window Duration `json:"window,omitzero"`
	// Threshold: a hand-off that waited longer trembles (default 5m). The
	// bee figure is ~50 s for a nectar receiver; agent hand-offs are
	// slower, so the default is minutes.
	Threshold Duration `json:"threshold,omitzero"`
	// GateThreshold overrides Threshold for gate stations (human
	// approvals); default Threshold.
	GateThreshold Duration `json:"gate_threshold,omitzero"`
	// ProductionWindow: how far back "the agents feeding it produced N
	// more" counts (default 1h).
	ProductionWindow Duration `json:"production_window,omitzero"`
}

func (c Config) withDefaults() Config {
	t := &c.Tremble
	if t.Window.Duration <= 0 {
		t.Window = dur(24 * time.Hour)
	}
	if t.Threshold.Duration <= 0 {
		t.Threshold = dur(5 * time.Minute)
	}
	if t.GateThreshold.Duration <= 0 {
		t.GateThreshold = t.Threshold
	}
	if t.ProductionWindow.Duration <= 0 {
		t.ProductionWindow = dur(time.Hour)
	}
	d := &c.Dance
	if d.Window.Duration <= 0 {
		d.Window = dur(30 * 24 * time.Hour)
	}
	if d.HalfLife.Duration <= 0 {
		d.HalfLife = dur(7 * 24 * time.Hour)
	}
	if d.SelfReportMinN <= 0 {
		d.SelfReportMinN = calibrate.DefaultMinN
	}
	if d.SelfReportWeight <= 0 {
		d.SelfReportWeight = 0.5
	}
	if c.Stigmergy.Window.Duration <= 0 {
		c.Stigmergy.Window = dur(24 * time.Hour)
	}
	if c.Stigmergy.Within.Duration <= 0 {
		c.Stigmergy.Within = dur(30 * time.Minute)
	}
	if c.Queenright.Window.Duration <= 0 {
		c.Queenright.Window = dur(time.Hour)
	}
	if c.Queenright.ActiveWithin.Duration <= 0 {
		c.Queenright.ActiveWithin = dur(30 * time.Minute)
	}
	if c.Smoker.MaxDuration.Duration <= 0 {
		c.Smoker.MaxDuration = dur(24 * time.Hour)
	}
	if c.Guard.Window.Duration <= 0 {
		c.Guard.Window = dur(24 * time.Hour)
	}
	if c.Guard.Bucket.Duration <= 0 {
		c.Guard.Bucket = dur(time.Hour)
	}
	if c.Drift.Window.Duration <= 0 {
		c.Drift.Window = dur(24 * time.Hour)
	}
	if c.Drift.History.Duration <= 0 {
		c.Drift.History = dur(30 * 24 * time.Hour)
	}
	h := &c.Homeostasis
	if h.Window.Duration <= 0 {
		h.Window = dur(24 * time.Hour)
	}
	if h.Step.Duration <= 0 {
		h.Step = dur(5 * time.Minute)
	}
	if h.Stale.Duration <= 0 {
		h.Stale = dur(10 * time.Minute)
	}
	if h.Bands == nil {
		h.Bands = DefaultBands()
	}
	if c.Efficiency.Window.Duration <= 0 {
		c.Efficiency.Window = dur(7 * 24 * time.Hour)
	}
	if c.Stores.Burn.Duration <= 0 {
		c.Stores.Burn = dur(time.Hour)
	}
	if c.Stores.BudgetBurn.Duration <= 0 {
		c.Stores.BudgetBurn = dur(7 * 24 * time.Hour)
	}
	if c.Nuc.Window.Duration <= 0 {
		c.Nuc.Window = dur(7 * 24 * time.Hour)
	}
	if c.Nuc.Hub == (NucThresholds{}) {
		c.Nuc.Hub = NucThresholds{Hosts: 3, Humans: 2, TurnsPerHour: 100}
	}
	if c.Nuc.Helm == (NucThresholds{}) {
		c.Nuc.Helm = NucThresholds{Hosts: 10, Humans: 5, TurnsPerHour: 1000}
	}
	if c.Decisions.Window.Duration <= 0 {
		c.Decisions.Window = dur(30 * 24 * time.Hour)
	}
	if c.Hygiene.Window.Duration <= 0 {
		c.Hygiene.Window = dur(7 * 24 * time.Hour)
	}
	if c.Hygiene.StaleAfter.Duration <= 0 {
		c.Hygiene.StaleAfter = dur(7 * 24 * time.Hour)
	}
	if c.Marginal.Window.Duration <= 0 {
		c.Marginal.Window = dur(24 * time.Hour)
	}
	if c.Marginal.Tail.Duration <= 0 {
		c.Marginal.Tail = dur(30 * time.Minute)
	}
	if c.Marginal.MinDuration.Duration <= 0 {
		c.Marginal.MinDuration = dur(30 * time.Minute)
	}
	sl := &c.Slack
	if sl.Window.Duration <= 0 {
		sl.Window = dur(time.Hour)
	}
	if sl.Low <= 0 {
		sl.Low = 0.1
	}
	if sl.High <= 0 {
		sl.High = 0.6
	}
	if sl.PlanLow <= 0 {
		sl.PlanLow = 0.05
	}
	if sl.PlanHigh <= 0 {
		sl.PlanHigh = 0.5
	}
	if c.Exploration.Window.Duration <= 0 {
		c.Exploration.Window = dur(7 * 24 * time.Hour)
	}
	if c.RoleMix.Window.Duration <= 0 {
		c.RoleMix.Window = dur(7 * 24 * time.Hour)
	}
	return c
}

// LoadConfig reads a colony config file; an empty path gives the defaults.
func LoadConfig(path string) (Config, error) {
	if path == "" {
		return Config{}.withDefaults(), nil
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
	for _, b := range c.Homeostasis.Bands {
		switch {
		case b.Name == "":
			return Config{}, fmt.Errorf("%s: band without a name", path)
		case b.Signal == SignalMetric && b.Metric == "":
			return Config{}, fmt.Errorf("%s: band %s needs metric", path, b.Name)
		case b.Signal == SignalPlanBurn && b.Window == "":
			return Config{}, fmt.Errorf("%s: band %s needs window", path, b.Name)
		case b.Signal != SignalMetric && b.Signal != SignalPlanBurn && b.Signal != SignalDailySpend && b.Signal != SignalErrorRate:
			return Config{}, fmt.Errorf("%s: band %s: unknown signal %q", path, b.Name, b.Signal)
		}
	}
	if c.Timezone != "" {
		if _, err := time.LoadLocation(c.Timezone); err != nil {
			return Config{}, fmt.Errorf("%s: timezone: %w", path, err)
		}
	}
	return c.withDefaults(), nil
}
