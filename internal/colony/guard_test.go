package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

func TestGuardView(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	var evs []model.Event
	n := 0
	decide := func(hour int, verdict, subject string, times int) {
		for range times {
			n++
			evs = append(evs, ev(colony.EventGuardDecision, at(time.Duration(hour)*time.Hour+time.Duration(n)*time.Second),
				map[string]string{colony.AttrGuardGate: "device_join", colony.AttrGuardSource: "relay", colony.AttrGuardVerdict: verdict,
					colony.AttrGuardSubject: subject, colony.AttrGuardReason: "not_in_roster"}))
		}
	}
	decide(0, "accept", "nestmate", 3)
	decide(0, "reject", "nestmate", 1)
	decide(0, "reject", "stranger", 2)
	decide(1, "reject", "nestmate", 2)
	decide(1, "accept", "nestmate", 2)
	evs = append(evs, ev(colony.EventToolsSelected, at(90*time.Minute), map[string]string{colony.AttrToolsServer: "gh",
		colony.AttrToolsDroppedCap: "3", colony.AttrToolsDroppedCol: "1"}))
	if _, err := st.WriteBatch(ctx, model.Batch{Events: evs}); err != nil {
		t.Fatal(err)
	}
	now := at(2 * time.Hour)
	svc := newService(t, st, now)
	rep, err := svc.Guard(ctx, now, 2*time.Hour, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 2 {
		t.Fatalf("rows %+v", rep.Rows)
	}
	dj, mt := rep.Rows[0], rep.Rows[1]
	if dj.Gate != "device_join" || dj.Accepts != 5 || dj.Rejects != 5 || dj.NestmateTotal != 8 || dj.NestmateRejects != 3 ||
		dj.StrangerRejects != 2 || dj.FalseRejectRate != 0.375 || dj.Reasons["not_in_roster"] != 5 {
		t.Errorf("device_join %+v", dj)
	}
	if mt.Gate != "mcp_tool" || mt.Source != "gh" || mt.Rejects != 4 || mt.FalseRejectRate != 1 || mt.Reasons["cap"] != 3 ||
		mt.Reasons["name_collision"] != 1 {
		t.Errorf("mcp_tool %+v", mt)
	}
	// The nestmate reject rate rises from 1/4 to 6/8.
	if len(rep.Buckets) != 2 || rep.Buckets[0].FalseRejectRate != 0.25 || rep.Buckets[0].StrangerRejects != 2 ||
		rep.Buckets[1].FalseRejectRate != 0.75 {
		t.Errorf("buckets %+v", rep.Buckets)
	}
	if rep.NestmateTotal != 12 || !near(rep.FalseRejectRate, 7.0/12) {
		t.Errorf("colony %v of %d", rep.FalseRejectRate, rep.NestmateTotal)
	}
	r := alert.Rule{Name: "g", Kind: alert.KindGuard, Window: alert.Duration{Duration: 2 * time.Hour}, Threshold: 0.5, MinTurns: 5}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	obs, _ := svc.Observe(ctx, r, now)
	if len(obs) != 1 || obs[0].Active || obs[0].Labels["gate"] != "device_join" {
		t.Errorf("min 5: %+v", obs)
	}
	r.MinTurns = 4
	obs, _ = svc.Observe(ctx, r, now)
	active := 0
	for _, o := range obs {
		if o.Active {
			active++
			if o.Labels["source"] != "gh" {
				t.Errorf("active %+v", o)
			}
		}
	}
	if active != 1 {
		t.Errorf("min 4: %+v", obs)
	}
}
