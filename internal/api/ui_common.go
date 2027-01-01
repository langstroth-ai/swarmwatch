package api

// Helpers shared by the UI-facing read endpoints (ui_*.go, PLAN.md WS4).

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// registerUI adds the WS4 read-only endpoints: the inspection home page,
// the agent leaderboard, inference health and hosts.
func (s *Server) registerUI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/inspection", s.inspection)
	mux.HandleFunc("GET /api/v1/agents", s.leaderboard)
	mux.HandleFunc("GET /api/v1/inference", s.inference)
	mux.HandleFunc("GET /api/v1/hosts", s.hosts)
}

// asOf reads ?at= (RFC 3339 or unix seconds) so a view can be evaluated at
// a past instant, e.g. over fixtures replayed into a DB. Default: now.
func asOf(r *http.Request) (time.Time, error) {
	at, err := parseTime(r.URL.Query().Get("at"))
	if err != nil {
		return time.Time{}, errors.New("at: want RFC 3339 or unix seconds")
	}
	if at.IsZero() {
		at = time.Now()
	}
	return at.UTC(), nil
}

// windowParam reads ?window= as a Go duration or a day count ("7d"),
// bounded to [1m, 90d].
func windowParam(r *http.Request, def time.Duration) (time.Duration, error) {
	v := r.URL.Query().Get("window")
	if v == "" {
		return def, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(v, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(days, "%d", &n); err != nil {
			return 0, errors.New("window: want a duration like 24h or 7d")
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			return 0, errors.New("window: want a duration like 24h or 7d")
		}
	}
	if d < time.Minute || d > 90*24*time.Hour {
		return 0, errors.New("window: between 1m and 90d")
	}
	return d, nil
}

// Quantiles are p50/p95 of a sample in milliseconds; N = 0 means no data.
type Quantiles struct {
	N   int     `json:"n"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
}

func quantiles(v []float64) Quantiles {
	if len(v) == 0 {
		return Quantiles{}
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	q := func(p float64) float64 {
		// nearest-rank
		i := int(math.Ceil(p*float64(len(s)))) - 1
		return s[max(0, min(i, len(s)-1))]
	}
	return Quantiles{N: len(s), P50: q(0.5), P95: q(0.95)}
}

// failed reports whether an outcome counts against an agent.
func failed(o model.Outcome) bool {
	switch o {
	case model.OutcomeError, model.OutcomeEmpty, model.OutcomeRefused, model.OutcomeAbandoned, model.OutcomeTimeout:
		return true
	}
	return false
}

// agentKey names a turn's agent for display and grouping: "name (runtime)",
// or the runtime alone when the agent has no name. The same name under two
// runtimes (every CLI's "main") is two agents.
func agentKey(t model.Turn) string { return agentLabel(t.AgentName, t.Runtime) }

func agentLabel(name, runtime string) string {
	switch {
	case name == "":
		return runtime
	case runtime == "":
		return name
	}
	return name + " (" + runtime + ")"
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.0f h ago", d.Hours())
	}
	return fmt.Sprintf("%.0f d ago", d.Hours()/24)
}

func span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		if m := int(d.Minutes()) % 60; m != 0 {
			return fmt.Sprintf("%dh %dm", int(d.Hours()), m)
		}
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%.1fd", d.Hours()/24)
}

func pct(v float64) string { return fmt.Sprintf("%.0f%%", 100*v) }

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
