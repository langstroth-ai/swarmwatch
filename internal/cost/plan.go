package cost

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"
)

// Duration is a time.Duration that reads and writes JSON as a Go duration
// string ("5h", "168h").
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
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// Window units.
const (
	UnitPercent         = "percent"          // the runtime reports used % (Claude status line)
	UnitAICredits       = "ai-credits"       // Copilot AI credits: Σ chat nano_aiu / 1e9
	UnitPremiumRequests = "premium-requests" // legacy Copilot premium requests
	UnitTurns           = "turns"
)

// Plan is a subscription plan or seat in the plan catalog (DESIGN.md §8.2).
// Plans are config, never hard-coded truth.
type Plan struct {
	ID       string  `json:"id"`
	Provider string  `json:"provider,omitempty"`
	Name     string  `json:"name,omitempty"`
	PriceUSD float64 `json:"price_usd"` // per period
	// Period is "monthly" (default) or "yearly", anchored at AnchorDay of
	// the month (default 1) in Timezone (default UTC); or any Go duration
	// ("720h") anchored at the Unix epoch.
	Period    string       `json:"period,omitempty"`
	AnchorDay int          `json:"anchor_day,omitempty"`
	Timezone  string       `json:"timezone,omitempty"`
	Windows   []PlanWindow `json:"windows,omitempty"`
}

// PlanWindow is one usage window of a plan: Claude's 5 h and 7 d windows
// (reported as percent by the status line), or a monthly allowance of
// counted units (Copilot AI credits).
type PlanWindow struct {
	Name string `json:"name"` // e.g. "five_hour", "seven_day", "monthly"
	// Length is the window length for rolling windows; zero means the
	// window is the plan's billing period.
	Length Duration `json:"length,omitzero"`
	Unit   string   `json:"unit"`
	// Limit is the allowance in Unit (100 for percent windows).
	Limit float64 `json:"limit,omitempty"`
}

// Validate checks a plan.
func (p Plan) Validate() error {
	if p.ID == "" {
		return fmt.Errorf("plan: id required")
	}
	if p.PriceUSD < 0 {
		return fmt.Errorf("plan %s: negative price", p.ID)
	}
	if _, err := p.periodLen(); err != nil {
		return err
	}
	if _, err := p.location(); err != nil {
		return err
	}
	for _, w := range p.Windows {
		if w.Name == "" || w.Unit == "" {
			return fmt.Errorf("plan %s: window needs name and unit", p.ID)
		}
		if w.Unit != UnitPercent && w.Limit <= 0 {
			return fmt.Errorf("plan %s window %s: limit required for unit %s", p.ID, w.Name, w.Unit)
		}
	}
	return nil
}

// Window returns the named window.
func (p Plan) Window(name string) (PlanWindow, bool) {
	for _, w := range p.Windows {
		if w.Name == name {
			return w, true
		}
	}
	return PlanWindow{}, false
}

func (p Plan) location() (*time.Location, error) {
	if p.Timezone == "" {
		return time.UTC, nil
	}
	return time.LoadLocation(p.Timezone)
}

// periodLen returns a fixed period length, or 0 for calendar periods.
func (p Plan) periodLen() (time.Duration, error) {
	switch p.Period {
	case "", "monthly", "yearly":
		return 0, nil
	}
	d, err := time.ParseDuration(p.Period)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("plan %s: bad period %q", p.ID, p.Period)
	}
	return d, nil
}

// PeriodAt returns the billing period [start, end) containing t.
func (p Plan) PeriodAt(t time.Time) (time.Time, time.Time) {
	if d, _ := p.periodLen(); d > 0 {
		start := time.Unix(0, (t.UnixNano()/int64(d))*int64(d)).UTC()
		if t.UnixNano() < 0 && t.UnixNano()%int64(d) != 0 {
			start = start.Add(-d)
		}
		return start, start.Add(d)
	}
	loc, err := p.location()
	if err != nil {
		loc = time.UTC
	}
	day := p.AnchorDay
	if day < 1 || day > 28 {
		day = 1
	}
	lt := t.In(loc)
	months := 1
	if p.Period == "yearly" {
		months = 12
	}
	start := time.Date(lt.Year(), lt.Month(), day, 0, 0, 0, 0, loc)
	if months == 12 {
		start = time.Date(lt.Year(), time.January, day, 0, 0, 0, 0, loc)
	}
	for start.After(lt) {
		start = start.AddDate(0, -months, 0)
	}
	for !start.AddDate(0, months, 0).After(lt) {
		start = start.AddDate(0, months, 0)
	}
	return start, start.AddDate(0, months, 0)
}

// Amortised returns the plan price amortised over [from, to): for every
// billing period it overlaps, price × overlap / period length.
func (p Plan) Amortised(from, to time.Time) float64 {
	if !to.After(from) || p.PriceUSD == 0 {
		return 0
	}
	var usd float64
	for t := from; t.Before(to); {
		ps, pe := p.PeriodAt(t)
		end := pe
		if to.Before(end) {
			end = to
		}
		usd += p.PriceUSD * float64(end.Sub(t)) / float64(pe.Sub(ps))
		t = end
	}
	return usd
}

// Allocate splits amount over keys in proportion to their units. Keys with
// non-positive units get nothing; with no units at all, nothing is
// allocated (the caller shows the amount as unallocated).
func Allocate(amount float64, units map[string]float64) map[string]float64 {
	var total float64
	for _, u := range units {
		if u > 0 {
			total += u
		}
	}
	out := make(map[string]float64, len(units))
	if total <= 0 {
		return out
	}
	for k, u := range units {
		if u > 0 {
			out[k] = amount * u / total
		}
	}
	return out
}

// CopilotCredits converts Copilot's github.copilot.nano_aiu (summed over
// chat spans only; invoke_agent spans repeat their chats' total) into AI
// credits (docs/spike/findings.md finding 4).
func CopilotCredits(nanoAIU float64) float64 { return nanoAIU / 1e9 }

// UsagePoint is one observation of a window's used ratio (0..1).
type UsagePoint struct {
	Time      time.Time `json:"time"`
	UsedRatio float64   `json:"used_ratio"`
}

// Forecast is a stores/runway forecast for one window (bee-inspired-design
// §15 "winter stores"): at the current burn, when does the window run out,
// and is that before it resets?
type Forecast struct {
	BurnPerHour float64   `json:"burn_per_hour"` // used-ratio per hour
	ExhaustAt   time.Time `json:"exhaust_at,omitzero"`
	ResetsAt    time.Time `json:"resets_at,omitzero"`
	// ExhaustsBeforeReset is the alert condition: projected exhaustion
	// lands before the reset.
	ExhaustsBeforeReset bool `json:"exhausts_before_reset"`
	Samples             int  `json:"samples"`
}

// Runway fits a least-squares line to the usage points since the last
// reset (a drop in used ratio starts a new window) and projects when the
// ratio reaches 1. With fewer than two points, or no upward burn, there is
// no exhaustion forecast.
func Runway(points []UsagePoint, resetsAt, now time.Time) Forecast {
	p := append([]UsagePoint(nil), points...)
	sort.Slice(p, func(i, j int) bool { return p[i].Time.Before(p[j].Time) })
	for i := len(p) - 1; i > 0; i-- {
		if p[i].UsedRatio < p[i-1].UsedRatio-1e-9 {
			p = p[i:]
			break
		}
	}
	f := Forecast{ResetsAt: resetsAt, Samples: len(p)}
	if len(p) < 2 {
		return f
	}
	t0 := p[0].Time
	var sx, sy, sxx, sxy float64
	for _, q := range p {
		x := q.Time.Sub(t0).Hours()
		sx += x
		sy += q.UsedRatio
		sxx += x * x
		sxy += x * q.UsedRatio
	}
	n := float64(len(p))
	den := n*sxx - sx*sx
	if den == 0 {
		return f
	}
	slope := (n*sxy - sx*sy) / den
	f.BurnPerHour = slope
	if slope <= 0 {
		return f
	}
	last := p[len(p)-1]
	if now.Before(last.Time) {
		now = last.Time
	}
	// Project from the latest observation at the fitted burn rate.
	cur := last.UsedRatio + slope*now.Sub(last.Time).Hours()
	hours := (1 - cur) / slope
	if hours < 0 {
		hours = 0
	}
	f.ExhaustAt = now.Add(time.Duration(math.Round(hours * float64(time.Hour))))
	f.ExhaustsBeforeReset = !resetsAt.IsZero() && f.ExhaustAt.Before(resetsAt)
	return f
}
