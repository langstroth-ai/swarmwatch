package colony

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Smoker mode (bee-inspired-design §10): a beekeeper's smoke dampens the
// colony's alarm response for the length of an inspection, then wears off.
// A smoker window mutes alert notifications for named hosts or endpoints
// (optionally only some rules) during planned work: upgrades, model swaps,
// driver updates. It always has an expiry (capped by Smoker.MaxDuration),
// alert state changes are still recorded, and every window and every
// suppressed notification is audited.
//
// An alert matches a window when any of its label values names one of the
// window's hosts or endpoints, and its rule is in the window's rules (or
// the window lists none).

var _ alert.Muter = (*Service)(nil)

// SmokerMatches reports whether window w mutes alert a. Pure.
func SmokerMatches(w store.SmokerWindow, a store.Alert) bool {
	if len(w.Rules) > 0 && !slices.Contains(w.Rules, a.Rule) {
		return false
	}
	for _, v := range a.Labels {
		if slices.Contains(w.Hosts, v) || slices.Contains(w.Endpoints, v) {
			return true
		}
	}
	return false
}

// Muted implements alert.Muter: a notification is suppressed when an
// active smoker window matches the alert, or when the alert is a member of
// an incident whose root is firing (alarm fan-out cap, incidents.go). Both
// are audited; expiries are audited on the way.
func (s *Service) Muted(ctx context.Context, a store.Alert, now time.Time) (bool, error) {
	if _, err := s.Store.LogSmokerExpiries(ctx, now); err != nil {
		return false, err
	}
	if root, err := s.grouped(ctx, a, now); err != nil {
		return false, err
	} else if root != "" {
		return true, s.Store.AppendSmokerAudit(ctx, []store.SmokerAudit{{WindowID: "incident:" + root, Action: "grouped",
			AlertID: a.ID, Rule: a.Rule, Detail: string(a.State), At: now}})
	}
	ws, err := s.Store.SmokerWindows(ctx, now)
	if err != nil {
		return false, err
	}
	for _, w := range ws {
		if w.Active(now) && SmokerMatches(w, a) {
			return true, s.Store.AppendSmokerAudit(ctx, []store.SmokerAudit{{WindowID: w.ID, Action: "suppressed", AlertID: a.ID,
				Rule: a.Rule, Detail: string(a.State), At: now}})
		}
	}
	return false, nil
}

// SmokerRequest opens a window.
type SmokerRequest struct {
	Hosts     []string `json:"hosts,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	Rules     []string `json:"rules,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	// Duration is required ("90m"); smoke wears off.
	Duration Duration `json:"duration"`
}

// ErrBadSmoker is returned for an invalid window request.
var ErrBadSmoker = errors.New("bad smoker window")

// OpenSmoker validates and stores a window starting at now.
func (s *Service) OpenSmoker(ctx context.Context, req SmokerRequest, now time.Time) (store.SmokerWindow, error) {
	maxD := s.cfg().Smoker.MaxDuration.Duration
	clean := func(v []string) []string {
		var out []string
		for _, x := range v {
			if x = strings.TrimSpace(x); x != "" && len(x) <= 200 {
				out = append(out, x)
			}
		}
		return out
	}
	w := store.SmokerWindow{Hosts: clean(req.Hosts), Endpoints: clean(req.Endpoints), Rules: clean(req.Rules),
		Reason: strings.TrimSpace(req.Reason), Start: now, Expires: now.Add(req.Duration.Duration)}
	switch {
	case len(w.Hosts)+len(w.Endpoints) == 0:
		return w, fmt.Errorf("%w: name at least one host or endpoint", ErrBadSmoker)
	case req.Duration.Duration <= 0:
		return w, fmt.Errorf("%w: duration is required", ErrBadSmoker)
	case req.Duration.Duration > maxD:
		return w, fmt.Errorf("%w: duration over the %s maximum", ErrBadSmoker, maxD)
	case len(w.Reason) > 200:
		return w, fmt.Errorf("%w: reason over 200 characters", ErrBadSmoker)
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	w.ID = "smk_" + hex.EncodeToString(b)
	return w, s.Store.AddSmokerWindow(ctx, w, now)
}

// EndSmoker ends a window early.
func (s *Service) EndSmoker(ctx context.Context, id string, now time.Time) error {
	return s.Store.EndSmokerWindow(ctx, id, now)
}

// SmokerReport lists windows and the audit trail.
type SmokerReport struct {
	Now     time.Time            `json:"now"`
	Active  []store.SmokerWindow `json:"active"`
	Recent  []store.SmokerWindow `json:"recent"` // over within the last day
	Audit   []store.SmokerAudit  `json:"audit"`
	MaxSpan string               `json:"max_duration"`
}

// Smoker lists active and recent windows (window 0 = one day back).
func (s *Service) Smoker(ctx context.Context, now time.Time, window time.Duration) (SmokerReport, error) {
	if window <= 0 {
		window = 24 * time.Hour
	}
	rep := SmokerReport{Now: now, Active: []store.SmokerWindow{}, Recent: []store.SmokerWindow{}, Audit: []store.SmokerAudit{},
		MaxSpan: s.cfg().Smoker.MaxDuration.String()}
	if _, err := s.Store.LogSmokerExpiries(ctx, now); err != nil {
		return rep, err
	}
	ws, err := s.Store.SmokerWindows(ctx, now.Add(-window))
	if err != nil {
		return rep, err
	}
	for _, w := range ws {
		if w.Active(now) {
			rep.Active = append(rep.Active, w)
		} else if !w.Start.After(now) {
			rep.Recent = append(rep.Recent, w)
		}
	}
	au, err := s.Store.SmokerAuditLog(ctx, 200)
	if err != nil {
		return rep, err
	}
	if au != nil {
		rep.Audit = au
	}
	return rep, nil
}

func (s *Service) smokerSamples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	ws, err := s.Store.SmokerWindows(ctx, now)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, w := range ws {
		if w.Active(now) {
			n++
		}
	}
	return []metrics.Sample{{Name: "swarmwatch_smoker_windows_active", Value: float64(n)}}, nil
}
