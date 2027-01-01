package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func TestIncidentsPure(t *testing.T) {
	s := func(id, rule string, since time.Duration, labels map[string]string) store.Alert {
		return store.Alert{ID: id, Rule: rule, State: store.AlertFiring, Since: at(since), Labels: labels}
	}
	as := []store.Alert{
		s("stall-1", "run-stalled", 0, map[string]string{"run_id": "r1"}), // earliest, but not about the host
		s("host", "host-offline", time.Minute, map[string]string{"host": "box"}),
		s("stall-2", "run-stalled", 2*time.Minute, map[string]string{"run_id": "r2"}),
		s("kv", "kv-cache-full", 0, map[string]string{"endpoint": "gpu-a"}),
		s("spend", "daily-spend", 0, nil),
	}
	stalls := []model.Stall{{RunID: "r1", HostID: "box"}, {RunID: "r2", HostID: "box"}}
	inc := colony.Incidents(as, stalls)
	if len(inc) != 1 || inc[0].Root.ID != "host" || len(inc[0].Members) != 2 || inc[0].Members[0].ID != "stall-1" ||
		len(inc[0].Keys) != 1 || inc[0].Keys[0] != "host:box" {
		t.Fatalf("incidents %+v", inc)
	}
}

// Through the engine: the host alert pages, the two stalls it caused don't.
func TestFanOutCapThroughEngine(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	now := at(0)
	if err := st.ReplaceStalls(ctx, []model.Stall{
		{SubjectKind: "run", SubjectID: "r1", RunID: "r1", State: "stalled", Reason: model.StallHostOffline, HostID: "box", EvaluatedAt: now},
		{SubjectKind: "run", SubjectID: "r2", RunID: "r2", State: "stalled", Reason: model.StallHostOffline, HostID: "box", EvaluatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	svc := newService(t, st, now)
	src := obsFunc(func() []alert.Observation {
		return []alert.Observation{
			{Labels: map[string]string{"host": "box"}, Active: true},
			{Labels: map[string]string{"run_id": "r1"}, Active: true},
			{Labels: map[string]string{"run_id": "r2"}, Active: true},
		}
	})
	rec := &recorder{}
	e := &alert.Engine{Source: st, Colony: src, Muter: svc, Notifiers: []alert.Notifier{rec}, Now: func() time.Time { return now },
		Rules: []alert.Rule{{Name: "x", Kind: alert.KindBottleneck, Window: alert.Duration{Duration: time.Hour}, Threshold: 1}}}
	notes, err := e.Evaluate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 3 || len(rec.notes) != 1 || rec.notes[0].Alert.Labels["host"] != "box" {
		t.Fatalf("delivered %+v of %+v", rec.notes, notes)
	}
	rep, _ := svc.Smoker(ctx, now, 0)
	grouped := 0
	for _, a := range rep.Audit {
		if a.Action == "grouped" {
			grouped++
		}
	}
	if grouped != 2 {
		t.Errorf("audit %+v", rep.Audit)
	}
}
