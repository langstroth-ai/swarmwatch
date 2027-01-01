package colony_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

type obsFunc func() []alert.Observation

func (f obsFunc) Observe(context.Context, alert.Rule, time.Time) ([]alert.Observation, error) {
	return f(), nil
}

type recorder struct {
	mu    sync.Mutex
	notes []alert.Notification
}

func (r *recorder) Name() string { return "rec" }
func (r *recorder) Notify(_ context.Context, n alert.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notes = append(r.notes, n)
	return nil
}

func TestSmokerMutesNamedHostsUntilItWearsOff(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	now := at(0)
	svc := newService(t, st, now)
	w, err := svc.OpenSmoker(ctx, colony.SmokerRequest{Endpoints: []string{"gpu-a"}, Reason: "driver update",
		Duration: alert.Duration{Duration: 90 * time.Minute}}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []colony.SmokerRequest{
		{Duration: alert.Duration{Duration: time.Hour}},                            // nothing named
		{Hosts: []string{"h"}},                                                     // no expiry
		{Hosts: []string{"h"}, Duration: alert.Duration{Duration: 25 * time.Hour}}, // over the cap
	} {
		if _, err := svc.OpenSmoker(ctx, bad, now); !errors.Is(err, colony.ErrBadSmoker) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	active := true
	src := obsFunc(func() []alert.Observation {
		return []alert.Observation{
			{Labels: map[string]string{"endpoint": "gpu-a"}, Value: 1, Active: active, Summary: "a"},
			{Labels: map[string]string{"endpoint": "gpu-b"}, Value: 1, Active: active, Summary: "b"},
		}
	})
	rec := &recorder{}
	clock := now
	e := &alert.Engine{Source: st, Colony: src, Muter: svc, Notifiers: []alert.Notifier{rec}, Now: func() time.Time { return clock },
		Rules: []alert.Rule{{Name: "kv", Kind: alert.KindBottleneck, Window: alert.Duration{Duration: time.Hour}, Threshold: 1}}}
	notes, err := e.Evaluate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 2 || len(rec.notes) != 1 || rec.notes[0].Alert.Labels["endpoint"] != "gpu-b" {
		t.Fatalf("notes %+v delivered %+v", notes, rec.notes)
	}
	for _, n := range notes {
		if n.Muted != (n.Alert.Labels["endpoint"] == "gpu-a") {
			t.Errorf("muted flag %+v", n)
		}
	}
	// The muted alert is still recorded as firing.
	as, _ := st.Alerts(ctx, false)
	if len(as) != 2 {
		t.Fatalf("alerts %+v", as)
	}
	// After the smoke wears off, the resolution of gpu-a is delivered.
	clock = now.Add(2 * time.Hour)
	active = false
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rec.notes) != 3 {
		t.Fatalf("after expiry %d notes delivered, want 3", len(rec.notes))
	}
	rep, err := svc.Smoker(ctx, clock, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Active) != 0 || len(rep.Recent) != 1 || rep.Recent[0].ID != w.ID {
		t.Errorf("windows %+v", rep)
	}
	var actions []string
	for _, a := range rep.Audit {
		actions = append(actions, a.Action)
	}
	// newest first: expired (at 90 m), suppressed (at 0), created (at 0)
	if len(actions) != 3 || actions[0] != "expired" || actions[1] != "suppressed" || actions[2] != "created" {
		t.Errorf("audit %v", rep.Audit)
	}
	if rep.Audit[1].AlertID == "" || rep.Audit[1].Rule != "kv" || !rep.Audit[0].At.Equal(now.Add(90*time.Minute)) {
		t.Errorf("audit detail %+v", rep.Audit)
	}
}

func TestSmokerEndEarlyAndRuleScope(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	svc := newService(t, st, at(0))
	w, err := svc.OpenSmoker(ctx, colony.SmokerRequest{Hosts: []string{"box"}, Rules: []string{"target-down"},
		Duration: alert.Duration{Duration: time.Hour}}, at(0))
	if err != nil {
		t.Fatal(err)
	}
	a := store.Alert{ID: "x", Rule: "target-down", Labels: map[string]string{"source": "box"}}
	if !colony.SmokerMatches(w, a) {
		t.Error("named host and rule should match")
	}
	a.Rule = "daily-spend"
	if colony.SmokerMatches(w, a) {
		t.Error("other rules are not muted")
	}
	if err := svc.EndSmoker(ctx, w.ID, at(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := svc.EndSmoker(ctx, w.ID, at(11*time.Minute)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ending twice: %v", err)
	}
	a.Rule = "target-down"
	if m, _ := svc.Muted(ctx, a, at(20*time.Minute)); m {
		t.Error("ended window still mutes")
	}
	rep, _ := svc.Smoker(ctx, at(2*time.Hour), 0)
	if len(rep.Audit) != 2 || rep.Audit[0].Action != "ended" {
		t.Errorf("audit %+v (an ended window is not also expired)", rep.Audit)
	}
}
