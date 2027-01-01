package colony

import (
	"context"
	"fmt"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
)

var _ alert.ColonyObserver = (*Service)(nil)

type observeFunc func(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error)

func (s *Service) observers() map[string]observeFunc {
	return map[string]observeFunc{
		alert.KindBottleneck: s.observeBottleneck,
		alert.KindRoleMix:    s.observeRoleMix,
		alert.KindQueenright: s.observeQueenright,
		alert.KindGuard:      s.observeGuard,
		alert.KindDrift:      s.observeDrift,
		alert.KindBand:       s.observeHomeostasis,
		alert.KindStores:     s.observeStores,
		alert.KindMarginal:   s.observeMarginal,
	}
}

// Observe evaluates a colony rule kind (alert.ColonyObserver).
func (s *Service) Observe(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	f, ok := s.observers()[r.Kind]
	if !ok {
		return nil, fmt.Errorf("colony: unknown rule kind %q", r.Kind)
	}
	return f(ctx, r, now)
}

func (s *Service) observeBottleneck(ctx context.Context, r alert.Rule, now time.Time) ([]alert.Observation, error) {
	rep, err := s.tremble(ctx, now, r.Window.Duration, r.Wait.Duration)
	if err != nil {
		return nil, err
	}
	var out []alert.Observation
	for _, st := range rep.Stations {
		if r.Station != "" && st.Station != r.Station {
			continue
		}
		out = append(out, alert.Observation{
			Labels: map[string]string{"station": st.Station},
			Value:  st.Tremble, Active: st.Tremble >= r.Threshold && st.Queued >= r.MinQueued,
			Summary: BottleneckSummary(st),
		})
	}
	return out, nil
}
