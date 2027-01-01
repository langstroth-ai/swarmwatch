package api_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func TestAlertsEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	firing := store.Alert{ID: "al_a", Rule: "daily-spend", Severity: "warning", State: store.AlertFiring, Value: 30, Threshold: 25,
		Summary: "spend", Since: now, FiredAt: now}
	resolved := store.Alert{ID: "al_b", Rule: "target-down", Severity: "critical", State: store.AlertResolved, Since: now, Resolved: now,
		Labels: map[string]string{"endpoint": "gpu-a"}}
	if err := st.SaveAlerts(ctx, []store.Alert{firing, resolved}, nil, []store.AlertTransition{
		{AlertID: "al_a", Rule: "daily-spend", State: store.AlertFiring, At: now},
		{AlertID: "al_b", Rule: "target-down", State: store.AlertResolved, At: now.Add(time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&api.Server{Store: st}).Handler())
	defer srv.Close()

	var active struct{ Alerts []store.Alert }
	if code := get(t, srv, "/api/v1/alerts", &active); code != 200 || len(active.Alerts) != 1 || active.Alerts[0].ID != "al_a" {
		t.Fatalf("active: %d %+v", code, active)
	}
	var all struct{ Alerts []store.Alert }
	if get(t, srv, "/api/v1/alerts?resolved=1", &all); len(all.Alerts) != 2 || all.Alerts[1].Labels["endpoint"] != "gpu-a" {
		t.Fatalf("all: %+v", all)
	}
	var hist struct{ History []store.AlertTransition }
	if get(t, srv, "/api/v1/alerts/history?limit=5", &hist); len(hist.History) != 2 || hist.History[0].AlertID != "al_b" {
		t.Fatalf("history: %+v", hist)
	}
}
