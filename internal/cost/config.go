package cost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"time"
)

// Config is the cost engine's configuration file (JSON; `swarmwatch serve
// -cost-config <file>`). Every section is optional: with no file the engine
// prices metered calls from the embedded LiteLLM seed, discovers billing
// accounts from telemetry, and writes no energy rows.
//
// Raw provider identifiers may appear here (to declare an account); they
// are hashed with the install's billing key before anything is stored, and
// never logged (docs/adr/0005).
type Config struct {
	Prices      PricesConfig          `json:"prices,omitzero"`
	Plans       []Plan                `json:"plans,omitempty"`
	Accounts    []AccountConfig       `json:"accounts,omitempty"`
	Tariffs     map[string]TariffSpec `json:"tariffs,omitempty"`
	Hosts       []HostConfig          `json:"hosts,omitempty"`
	CostCenters []CenterConfig        `json:"cost_centers,omitempty"`
	// EnergyWindow is the settlement window for energy rows (default 1h).
	EnergyWindow Duration `json:"energy_window,omitzero"`
	// EnergyLag is how long after a window ends it is settled (default 2m),
	// so late scrapes and late spans land first.
	EnergyLag Duration `json:"energy_lag,omitzero"`
}

// PricesConfig overrides and extends the price table.
type PricesConfig struct {
	// LiteLLMFiles are extra LiteLLM snapshots, each effective from its
	// date (a newer snapshot never reprices history before that date).
	LiteLLMFiles []LiteLLMFile `json:"litellm_files,omitempty"`
	// Overrides are per-model prices (contracts, private models), effective
	// from their date; other models fall through to the table.
	Overrides []PriceOverride `json:"overrides,omitempty"`
	// Multipliers scale prices per provider/model (discounts, batch).
	Multipliers []Multiplier `json:"multipliers,omitempty"`
}

// LiteLLMFile is a local LiteLLM snapshot.
type LiteLLMFile struct {
	Path      string    `json:"path"`
	ID        string    `json:"id"`
	Effective time.Time `json:"effective"`
}

// PriceOverride is a set of per-model prices from a date.
type PriceOverride struct {
	ID        string           `json:"id"`
	Effective time.Time        `json:"effective,omitzero"`
	Models    map[string]Price `json:"models"`
}

// AccountConfig declares a billing account or configures a discovered one.
//
// Exactly one way of naming the account applies, in order: AccountID (an
// existing ba_ id shown in the UI), the first of Identifiers (raw provider
// ids, hashed at load), else Key (a config-local name hashed as identifier
// type "config.key"). Copilot seats, local-energy hosts and plans that
// telemetry can't discover are declared this way.
type AccountConfig struct {
	Key         string             `json:"key"`
	AccountID   string             `json:"account_id,omitempty"`
	Provider    string             `json:"provider,omitempty"`
	Kind        string             `json:"kind,omitempty"` // metered-api | subscription-plan | seat | local-compute
	Label       string             `json:"label,omitempty"`
	Plan        string             `json:"plan,omitempty"`
	PriceSource string             `json:"price_source,omitempty"`
	CostCenter  string             `json:"cost_center,omitempty"`
	Identifiers []IdentifierConfig `json:"identifiers,omitempty"`
	// Match assigns calls that carry no account attribute to this account
	// (e.g. every copilot-cli call → the Copilot seat). Telemetry always
	// wins over Match.
	Match *AccountMatch `json:"match,omitempty"`
}

// IdentifierConfig is a raw provider identifier to hash.
type IdentifierConfig struct {
	Type  string `json:"type"` // e.g. github.org, anthropic.organization_id
	Value string `json:"value"`
}

// AccountMatch selects calls for a declared account. Empty lists match any.
type AccountMatch struct {
	Runtimes  []string `json:"runtimes,omitempty"`
	Providers []string `json:"providers,omitempty"`
	Models    []string `json:"models,omitempty"` // path.Match patterns on the normalised model name
}

// Matches reports whether a call matches.
func (m AccountMatch) Matches(runtime, provider, modelName string) bool {
	return anyEq(m.Runtimes, runtime) && anyEq(m.Providers, provider) && anyGlob(m.Models, NormaliseModel(modelName))
}

func anyEq(list []string, v string) bool {
	if len(list) == 0 {
		return true
	}
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

func anyGlob(list []string, v string) bool {
	if len(list) == 0 {
		return true
	}
	for _, x := range list {
		if ok, _ := path.Match(strings.ToLower(x), v); ok {
			return true
		}
	}
	return false
}

// HostConfig describes a local-compute host: where its power comes from,
// how to price it, and which model calls it served.
type HostConfig struct {
	Name string `json:"name"`
	// Power lists component power gauges (watts after Scale) summed into
	// P_component; each distinct label set of a metric is one series.
	Power []PowerMetric `json:"power,omitempty"`
	// WallMeter, when set, wins over Power: it is wall power already, so
	// BaseWatts and PSUEfficiency are not applied.
	WallMeter     *PowerMetric `json:"wall_meter,omitempty"`
	BaseWatts     float64      `json:"base_watts,omitempty"`
	PSUEfficiency float64      `json:"psu_efficiency,omitempty"`
	// MaxGap stops integration across longer sample gaps (default 5m).
	MaxGap Duration `json:"max_gap,omitzero"`
	Tariff string   `json:"tariff"` // key into Config.Tariffs
	// Models and Endpoints decide which model calls ran here: a call whose
	// normalised model matches a Models pattern, or whose
	// swarmwatch.inference.endpoint / server.address attribute is in
	// Endpoints. Endpoints are also scrape target names for α/β.
	Models    []string `json:"models,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	// Alpha/Beta fix the split weights; zero derives them from measured
	// prefill/decode throughput on the endpoints, else 1:1.
	Alpha float64 `json:"alpha,omitempty"`
	Beta  float64 `json:"beta,omitempty"`
	// SpreadIdle spreads idle energy over the window's requests instead of
	// keeping it in the host's idle bucket (the default).
	SpreadIdle bool `json:"spread_idle,omitempty"`
	// Account is the AccountConfig key that pays for this host's energy
	// (a local-compute account). Empty: the host's own synthetic account.
	Account string `json:"account,omitempty"`
}

// PowerMetric selects a power gauge.
type PowerMetric struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels,omitempty"` // all must match
	Scale  float64           `json:"scale,omitempty"`  // multiply to get watts (default 1; e.g. 1e-6 for µW)
}

// Matches reports whether a point's labels match.
func (p PowerMetric) Matches(labels map[string]string) bool {
	for k, v := range p.Labels {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// ScaleOr1 returns the scale, defaulting to 1.
func (p PowerMetric) ScaleOr1() float64 {
	if p.Scale == 0 {
		return 1
	}
	return p.Scale
}

// RunsModel reports whether a call ran on this host.
func (h HostConfig) RunsModel(modelName, endpoint string) bool {
	if endpoint != "" {
		for _, e := range h.Endpoints {
			if strings.EqualFold(e, endpoint) {
				return true
			}
		}
	}
	return len(h.Models) > 0 && modelName != "" && anyGlob(h.Models, NormaliseModel(modelName))
}

// CenterConfig groups accounts, agents and hosts under a name (labels for
// grouping; budgets and chargeback are not built).
type CenterConfig struct {
	Name     string   `json:"name"`
	Accounts []string `json:"accounts,omitempty"` // account keys, ba_ ids or labels
	Agents   []string `json:"agents,omitempty"`
	Hosts    []string `json:"hosts,omitempty"`
}

// LoadConfig reads a JSON config file. Unknown fields are errors, so typos
// don't silently disable pricing.
func LoadConfig(file string) (*Config, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return ParseConfig(b)
}

// ParseConfig parses and validates a JSON config.
func ParseConfig(b []byte) (*Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("cost config: %w", err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate checks cross-references.
func (c *Config) Validate() error {
	plans := map[string]bool{}
	for _, p := range c.Plans {
		if err := p.Validate(); err != nil {
			return err
		}
		if plans[p.ID] {
			return fmt.Errorf("cost config: duplicate plan %s", p.ID)
		}
		plans[p.ID] = true
	}
	keys := map[string]bool{}
	for _, a := range c.Accounts {
		if a.Key == "" {
			return fmt.Errorf("cost config: account without key")
		}
		if keys[a.Key] {
			return fmt.Errorf("cost config: duplicate account %s", a.Key)
		}
		keys[a.Key] = true
		if a.Plan != "" && !plans[a.Plan] {
			return fmt.Errorf("cost config: account %s: unknown plan %s", a.Key, a.Plan)
		}
		switch a.Kind {
		case "", "unknown", "metered-api", "subscription-plan", "seat", "local-compute":
		default:
			return fmt.Errorf("cost config: account %s: unknown kind %s", a.Key, a.Kind)
		}
		if a.AccountID != "" && !strings.HasPrefix(a.AccountID, "ba_") {
			return fmt.Errorf("cost config: account %s: account_id must be a ba_ id", a.Key)
		}
		for _, id := range a.Identifiers {
			if id.Type == "" || strings.TrimSpace(id.Value) == "" {
				return fmt.Errorf("cost config: account %s: identifier needs type and value", a.Key)
			}
		}
	}
	for name, t := range c.Tariffs {
		if _, err := t.Tariff(); err != nil {
			return fmt.Errorf("cost config: tariff %s: %w", name, err)
		}
	}
	hosts := map[string]bool{}
	for _, h := range c.Hosts {
		if h.Name == "" {
			return fmt.Errorf("cost config: host without name")
		}
		if hosts[h.Name] {
			return fmt.Errorf("cost config: duplicate host %s", h.Name)
		}
		hosts[h.Name] = true
		if _, ok := c.Tariffs[h.Tariff]; !ok {
			return fmt.Errorf("cost config: host %s: unknown tariff %q", h.Name, h.Tariff)
		}
		if len(h.Power) == 0 && h.WallMeter == nil {
			return fmt.Errorf("cost config: host %s: needs power metrics or a wall meter", h.Name)
		}
		if h.PSUEfficiency < 0 || h.PSUEfficiency > 1 {
			return fmt.Errorf("cost config: host %s: psu_efficiency must be in (0,1]", h.Name)
		}
		if h.Account != "" && !keys[h.Account] {
			return fmt.Errorf("cost config: host %s: unknown account %s", h.Name, h.Account)
		}
	}
	for _, o := range c.Prices.Overrides {
		if o.ID == "" {
			return fmt.Errorf("cost config: price override without id")
		}
	}
	for _, f := range c.Prices.LiteLLMFiles {
		if f.Path == "" || f.ID == "" || f.Effective.IsZero() {
			return fmt.Errorf("cost config: litellm file needs path, id and effective")
		}
	}
	for _, cc := range c.CostCenters {
		if cc.Name == "" {
			return fmt.Errorf("cost config: cost centre without name")
		}
	}
	return nil
}

// Plan returns the plan with id.
func (c *Config) Plan(id string) (Plan, bool) {
	if c == nil {
		return Plan{}, false
	}
	for _, p := range c.Plans {
		if p.ID == id {
			return p, true
		}
	}
	return Plan{}, false
}

// Window returns the energy settlement window and lag.
func (c *Config) Window() (window, lag time.Duration) {
	window, lag = time.Hour, 2*time.Minute
	if c != nil && c.EnergyWindow.Duration > 0 {
		window = c.EnergyWindow.Duration
	}
	if c != nil && c.EnergyLag.Duration > 0 {
		lag = c.EnergyLag.Duration
	}
	return window, lag
}

// BuildPriceTable returns the seed plus the configured snapshots,
// overrides and multipliers.
func (c *Config) BuildPriceTable() (*PriceTable, error) {
	t := &PriceTable{}
	if err := t.LoadSeed(); err != nil {
		return nil, err
	}
	if c == nil {
		return t, nil
	}
	for _, f := range c.Prices.LiteLLMFiles {
		fh, err := os.Open(f.Path)
		if err != nil {
			return nil, err
		}
		err = t.LoadLiteLLM(fh, f.ID, f.Effective)
		fh.Close()
		if err != nil {
			return nil, err
		}
	}
	for _, o := range c.Prices.Overrides {
		t.AddOverrides(o.ID, o.Effective, o.Models)
	}
	for _, m := range c.Prices.Multipliers {
		t.AddMultiplier(m)
	}
	return t, nil
}
