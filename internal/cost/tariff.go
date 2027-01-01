package cost

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TariffSpec is a configurable electricity tariff (DESIGN.md §8.3):
// seasonal base rates, time-of-use windows within a season, and an
// optional on-site solar share that offsets grid kWh.
//
// Resolution for an instant: the first season whose months contain it
// (else the top-level rate), then the first time-of-use window of that
// season that contains the local time of day and weekday (else the
// season's rate). Solar share s prices that fraction of the energy at
// SolarRate (default 0: self-generated) and the rest at the grid rate.
type TariffSpec struct {
	// Timezone is an IANA name for time-of-use windows; empty = UTC.
	Timezone   string   `json:"timezone,omitempty"`
	USDPerKWh  float64  `json:"usd_per_kwh"`
	Seasons    []Season `json:"seasons,omitempty"`
	SolarShare float64  `json:"solar_share,omitempty"` // 0..1 of consumption covered by on-site solar
	SolarRate  float64  `json:"solar_usd_per_kwh,omitempty"`
}

// Season is a set of months with its own base rate and time-of-use windows.
type Season struct {
	Name      string      `json:"name,omitempty"`
	Months    []int       `json:"months"` // 1..12
	USDPerKWh float64     `json:"usd_per_kwh"`
	TimeOfUse []TOUWindow `json:"time_of_use,omitempty"`
}

// TOUWindow is a daily time-of-use window, local time, [From, To). A window
// with To <= From wraps past midnight. Weekdays empty = every day.
type TOUWindow struct {
	Name      string   `json:"name,omitempty"`
	From      string   `json:"from"` // "16:00"
	To        string   `json:"to"`   // "21:00"
	Weekdays  []string `json:"weekdays,omitempty"`
	USDPerKWh float64  `json:"usd_per_kwh"`
}

// Tariff compiles the spec into a Tariff. Effective rate = grid × (1−s) +
// solar × s.
func (s TariffSpec) Tariff() (Tariff, error) {
	loc := time.UTC
	if s.Timezone != "" {
		l, err := time.LoadLocation(s.Timezone)
		if err != nil {
			return nil, fmt.Errorf("tariff timezone: %w", err)
		}
		loc = l
	}
	if s.SolarShare < 0 || s.SolarShare > 1 {
		return nil, fmt.Errorf("tariff solar_share %v not in [0,1]", s.SolarShare)
	}
	type win struct {
		from, to int // minutes of day
		days     map[time.Weekday]bool
		rate     float64
	}
	type season struct {
		months map[time.Month]bool
		rate   float64
		wins   []win
	}
	var seasons []season
	for _, se := range s.Seasons {
		cs := season{months: map[time.Month]bool{}, rate: se.USDPerKWh}
		for _, m := range se.Months {
			if m < 1 || m > 12 {
				return nil, fmt.Errorf("season %q: month %d", se.Name, m)
			}
			cs.months[time.Month(m)] = true
		}
		for _, w := range se.TimeOfUse {
			f, err := parseClock(w.From)
			if err != nil {
				return nil, err
			}
			t, err := parseClock(w.To)
			if err != nil {
				return nil, err
			}
			cw := win{from: f, to: t, rate: w.USDPerKWh}
			if len(w.Weekdays) > 0 {
				cw.days = map[time.Weekday]bool{}
				for _, d := range w.Weekdays {
					wd, err := parseWeekday(d)
					if err != nil {
						return nil, err
					}
					cw.days[wd] = true
				}
			}
			cs.wins = append(cs.wins, cw)
		}
		seasons = append(seasons, cs)
	}
	base, share, solar := s.USDPerKWh, s.SolarShare, s.SolarRate
	return func(at time.Time) float64 {
		lt := at.In(loc)
		grid := base
		for _, se := range seasons {
			if !se.months[lt.Month()] {
				continue
			}
			grid = se.rate
			mod := lt.Hour()*60 + lt.Minute()
			for _, w := range se.wins {
				if w.days != nil && !w.days[lt.Weekday()] {
					continue
				}
				in := mod >= w.from && mod < w.to
				if w.to <= w.from { // wraps midnight
					in = mod >= w.from || mod < w.to
				}
				if in {
					grid = w.rate
					break
				}
			}
			break
		}
		return grid*(1-share) + solar*share
	}, nil
}

func parseClock(s string) (int, error) {
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 24 || mm < 0 || mm > 59 || (hh == 24 && mm != 0) {
		return 0, fmt.Errorf("bad clock time %q (want HH:MM)", s)
	}
	return hh*60 + mm, nil
}

func parseWeekday(s string) (time.Weekday, error) {
	k := strings.ToLower(strings.TrimSpace(s))
	for d := time.Sunday; d <= time.Saturday; d++ {
		n := strings.ToLower(d.String())
		if k == n || k == n[:3] {
			return d, nil
		}
	}
	return 0, fmt.Errorf("bad weekday %q", s)
}
