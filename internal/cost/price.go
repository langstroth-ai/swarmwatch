// Package cost is the cost engine (DESIGN.md §8): it turns usage and power
// into append-only ledger rows across the three billing models.
//
//   - Metered: an effective-dated price table seeded from LiteLLM
//     (seed.go), with per-model prices and per-provider contract
//     multipliers from config (price.go).
//   - Subscription: a plan catalog with windows and allowances, amortised
//     effective cost, and stores/runway forecasts (plan.go).
//   - Compute: power → energy through EnergyModel, priced with a
//     time-of-use/seasonal/solar Tariff, split across requests by work with
//     a separate idle bucket (energy.go, tariff.go).
//
// Everything here is pure: no I/O beyond the readers passed in. The ledger
// writer (internal/ledger) applies it to stored records.
package cost

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Price is a per-token price set for one model, in USD per token.
type Price struct {
	Input      float64 `json:"input_cost_per_token"`
	Output     float64 `json:"output_cost_per_token"`
	CacheRead  float64 `json:"cache_read_input_token_cost"`
	CacheWrite float64 `json:"cache_creation_input_token_cost"`
	Reasoning  float64 `json:"output_cost_per_reasoning_token"`
	// CacheWrite1h prices cache writes with a 1-hour TTL (Anthropic);
	// zero falls back to CacheWrite.
	CacheWrite1h float64 `json:"cache_creation_input_token_cost_above_1hr"`
	Provider     string  `json:"litellm_provider"`
	// Tiers are long-context prices (LiteLLM "_above_<N>k_tokens"), sorted
	// by threshold. A call whose prompt (input + cache read + cache write)
	// exceeds a tier's threshold is priced with that tier's non-zero fields.
	Tiers []PriceTier `json:"tiers,omitempty"`
}

// PriceTier is a long-context price tier.
type PriceTier struct {
	AboveTokens int64   `json:"above_tokens"`
	Input       float64 `json:"input,omitempty"`
	Output      float64 `json:"output,omitempty"`
	CacheRead   float64 `json:"cache_read,omitempty"`
	CacheWrite  float64 `json:"cache_write,omitempty"`
}

// Cost prices one call's usage. Reasoning tokens are part of output tokens;
// a separate reasoning price reprices only the delta.
func (p Price) Cost(u model.Usage) float64 { return p.CostWithCacheTTL(u, 0) }

// CostWithCacheTTL is Cost where cacheWrite1h of the usage's cache-write
// tokens were written with a 1-hour TTL (Claude Code reports
// cache_creation_1h_tokens) and are priced at CacheWrite1h.
func (p Price) CostWithCacheTTL(u model.Usage, cacheWrite1h int64) float64 {
	cacheWrite1h = min(max(cacheWrite1h, 0), u.CacheWriteTokens)
	in, out, cr, cw := p.Input, p.Output, p.CacheRead, p.CacheWrite
	prompt := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
	for _, t := range p.Tiers {
		if prompt <= t.AboveTokens {
			break
		}
		in, out, cr, cw = orF(t.Input, in), orF(t.Output, out), orF(t.CacheRead, cr), orF(t.CacheWrite, cw)
	}
	cw1h := orF(p.CacheWrite1h, cw)
	amount := float64(u.InputTokens)*in + float64(u.OutputTokens)*out +
		float64(u.CacheReadTokens)*cr + float64(u.CacheWriteTokens-cacheWrite1h)*cw + float64(cacheWrite1h)*cw1h
	if p.Reasoning > 0 {
		amount += float64(u.ReasoningTokens) * (p.Reasoning - out)
	}
	return amount
}

func orF(v, def float64) float64 {
	if v != 0 {
		return v
	}
	return def
}

// Scaled returns p with every price multiplied by m (contract discounts).
func (p Price) Scaled(m float64) Price {
	q := p
	q.Input, q.Output, q.CacheRead, q.CacheWrite, q.Reasoning = p.Input*m, p.Output*m, p.CacheRead*m, p.CacheWrite*m, p.Reasoning*m
	q.CacheWrite1h = p.CacheWrite1h * m
	q.Tiers = make([]PriceTier, len(p.Tiers))
	for i, t := range p.Tiers {
		q.Tiers[i] = PriceTier{AboveTokens: t.AboveTokens, Input: t.Input * m, Output: t.Output * m, CacheRead: t.CacheRead * m, CacheWrite: t.CacheWrite * m}
	}
	return q
}

// Multiplier scales prices for a provider and/or model pattern over a time
// range: contract discounts, batch pricing, or a reseller markup.
type Multiplier struct {
	Provider string    `json:"provider,omitempty"` // LiteLLM provider, e.g. anthropic; empty = any
	Model    string    `json:"model,omitempty"`    // path.Match pattern on the normalised name; empty = any
	Factor   float64   `json:"factor"`             // 0.8 = 20% discount
	From     time.Time `json:"from,omitzero"`
	To       time.Time `json:"to,omitzero"` // exclusive; zero = open
	Label    string    `json:"label,omitempty"`
}

func (m Multiplier) applies(provider, name string, at time.Time) bool {
	if m.Provider != "" && !strings.EqualFold(m.Provider, provider) {
		return false
	}
	if m.Model != "" {
		if ok, _ := path.Match(strings.ToLower(m.Model), name); !ok {
			return false
		}
	}
	if !m.From.IsZero() && at.Before(m.From) {
		return false
	}
	return m.To.IsZero() || at.Before(m.To)
}

// PriceTable is an effective-dated set of prices. Historical cost never
// changes when a newer table is added: lookups use the table in effect at
// the time of the call. It is not safe for concurrent mutation; build it
// once, then share it read-only.
type PriceTable struct {
	versions    []priceVersion
	multipliers []Multiplier
}

type priceVersion struct {
	id        string
	effective time.Time
	prices    map[string]Price
	overlay   bool // an override version: falls through to older versions on a miss
}

var tierRe = regexp.MustCompile(`^(input_cost_per_token|output_cost_per_token|cache_read_input_token_cost|cache_creation_input_token_cost)_above_([0-9]+)k_tokens$`)

// LoadLiteLLM adds a table version from LiteLLM's MIT-licensed
// model_prices_and_context_window.json format (unknown keys ignored;
// entries without a token price skipped, so they stay "unknown" rather than
// pricing at $0).
func (t *PriceTable) LoadLiteLLM(r io.Reader, id string, effective time.Time) error {
	var raw map[string]map[string]any
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return fmt.Errorf("price table %s: %w", id, err)
	}
	prices := make(map[string]Price, len(raw))
	for name, e := range raw {
		if name == "sample_spec" {
			continue
		}
		in, okIn := e["input_cost_per_token"].(float64)
		out, okOut := e["output_cost_per_token"].(float64)
		if !okIn && !okOut {
			continue
		}
		p := Price{Input: in, Output: out}
		p.CacheRead, _ = e["cache_read_input_token_cost"].(float64)
		p.CacheWrite, _ = e["cache_creation_input_token_cost"].(float64)
		p.Reasoning, _ = e["output_cost_per_reasoning_token"].(float64)
		p.CacheWrite1h, _ = e["cache_creation_input_token_cost_above_1hr"].(float64)
		p.Provider, _ = e["litellm_provider"].(string)
		tiers := map[int64]*PriceTier{}
		for k, v := range e {
			m := tierRe.FindStringSubmatch(k)
			f, ok := v.(float64)
			if m == nil || !ok {
				continue
			}
			n, _ := strconv.ParseInt(m[2], 10, 64)
			tr := tiers[n*1000]
			if tr == nil {
				tr = &PriceTier{AboveTokens: n * 1000}
				tiers[n*1000] = tr
			}
			switch m[1] {
			case "input_cost_per_token":
				tr.Input = f
			case "output_cost_per_token":
				tr.Output = f
			case "cache_read_input_token_cost":
				tr.CacheRead = f
			case "cache_creation_input_token_cost":
				tr.CacheWrite = f
			}
		}
		for _, tr := range tiers {
			p.Tiers = append(p.Tiers, *tr)
		}
		sort.Slice(p.Tiers, func(i, j int) bool { return p.Tiers[i].AboveTokens < p.Tiers[j].AboveTokens })
		prices[strings.ToLower(name)] = p
	}
	t.Add(id, effective, prices)
	return nil
}

// Add adds a full table version: from its effective time it replaces every
// older version.
func (t *PriceTable) Add(id string, effective time.Time, prices map[string]Price) {
	t.add(priceVersion{id: id, effective: effective, prices: lowerKeys(prices)})
}

// AddOverrides adds an override version (prices from config or a
// contract): from its effective time its models win, and every other model
// falls through to the table underneath.
func (t *PriceTable) AddOverrides(id string, effective time.Time, prices map[string]Price) {
	t.add(priceVersion{id: id, effective: effective, prices: lowerKeys(prices), overlay: true})
}

// AddMultiplier registers a contract multiplier.
func (t *PriceTable) AddMultiplier(m Multiplier) { t.multipliers = append(t.multipliers, m) }

func (t *PriceTable) add(v priceVersion) {
	t.versions = append(t.versions, v)
	sort.SliceStable(t.versions, func(i, j int) bool { return t.versions[i].effective.Before(t.versions[j].effective) })
}

func lowerKeys(in map[string]Price) map[string]Price {
	out := make(map[string]Price, len(in))
	for k, v := range in {
		out[strings.ToLower(k)] = v
	}
	return out
}

// Versions returns the version ids and effective times, oldest first.
func (t *PriceTable) Versions() []PriceVersionInfo {
	out := make([]PriceVersionInfo, len(t.versions))
	for i, v := range t.versions {
		out[i] = PriceVersionInfo{ID: v.id, Effective: v.effective, Models: len(v.prices), Override: v.overlay}
	}
	return out
}

// PriceVersionInfo describes one table version.
type PriceVersionInfo struct {
	ID        string    `json:"id"`
	Effective time.Time `json:"effective"`
	Models    int       `json:"models"`
	Override  bool      `json:"override"`
}

// Lookup returns the price for a model at time at, plus the table version
// id. Model names are matched case-insensitively, then with provider
// prefixes ("anthropic/…") and date suffixes stripped, then with dots as
// dashes ("claude-haiku-5.5" → "claude-haiku-5-5").
func (t *PriceTable) Lookup(modelName string, at time.Time) (Price, string, bool) {
	return t.LookupProvider("", modelName, at)
}

// LookupProvider is Lookup that first tries "<provider>/<model>" and
// "<provider>.<model>" keys, for
// providers whose prices differ from the first-party list (bedrock, azure).
// Contract multipliers are applied to the result.
func (t *PriceTable) LookupProvider(provider, modelName string, at time.Time) (Price, string, bool) {
	cands := candidates(modelName)
	if provider != "" {
		pc := make([]string, 0, len(cands)*3)
		pre := strings.ToLower(provider)
		for _, c := range cands {
			// LiteLLM spells provider variants both ways:
			// "azure/gpt-…", "us.anthropic.claude-…".
			pc = append(pc, pre+"/"+c, pre+"."+c)
		}
		cands = append(pc, cands...)
	}
	for i := len(t.versions) - 1; i >= 0; i-- {
		v := t.versions[i]
		if v.effective.After(at) {
			continue
		}
		for _, c := range cands {
			if p, ok := v.prices[c]; ok {
				return t.scale(p, cands[len(cands)-1], at), v.id, true
			}
		}
		if !v.overlay {
			return Price{}, v.id, false
		}
	}
	return Price{}, "", false
}

func (t *PriceTable) scale(p Price, name string, at time.Time) Price {
	for _, m := range t.multipliers {
		if m.applies(p.Provider, name, at) && m.Factor > 0 {
			p = p.Scaled(m.Factor)
		}
	}
	return p
}

// NormaliseModel returns the canonical lower-case model name used for
// lookups and grouping (provider prefix and date suffix stripped).
func NormaliseModel(name string) string {
	c := candidates(name)
	return c[len(c)-1]
}

func candidates(name string) []string {
	n := strings.ToLower(strings.TrimSpace(name))
	out := []string{n}
	add := func(s string) {
		for _, o := range out {
			if o == s {
				return
			}
		}
		out = append(out, s)
	}
	if i := strings.LastIndex(n, "/"); i >= 0 {
		add(n[i+1:])
	}
	// "claude-haiku-4-5-20251001" -> "claude-haiku-4-5"
	for _, c := range append([]string(nil), out...) {
		if i := strings.LastIndex(c, "-"); i >= 0 && len(c)-i-1 == 8 && isDigits(c[i+1:]) {
			add(c[:i])
		}
	}
	// "claude-haiku-5.5" -> "claude-haiku-5-5"
	for _, c := range append([]string(nil), out...) {
		if strings.Contains(c, ".") {
			add(strings.ReplaceAll(c, ".", "-"))
		}
	}
	return out
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// Metered prices one model call's usage. It returns ok=false when the
// model is not in the table (the caller records an "unknown" row rather
// than a silent zero).
func (t *PriceTable) Metered(subjectKind, subjectID, modelName string, u model.Usage, at time.Time) (model.CostRecord, bool) {
	p, ver, ok := t.Lookup(modelName, at)
	if !ok {
		return model.CostRecord{}, false
	}
	amount := p.Cost(u)
	return model.CostRecord{
		ID:           fmt.Sprintf("metered:%s:%s:%d", subjectKind, subjectID, at.UnixNano()),
		SubjectKind:  subjectKind,
		SubjectID:    subjectID,
		BillingModel: model.BillingMetered,
		Quantity:     float64(u.Total()),
		Unit:         "tokens",
		AmountUSD:    amount,
		Confidence:   1,
		Source:       "price-table:" + ver,
		Start:        at,
		End:          at,
	}, true
}
