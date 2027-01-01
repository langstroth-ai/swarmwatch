package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func colonyServer(t *testing.T) (*httptest.Server, *sqlite.Store) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := httptest.NewServer((&api.Server{Store: st, Colony: colonyAPI(st)}).Handler())
	t.Cleanup(srv.Close)
	return srv, st
}

func colonyAPI(st *sqlite.Store) *api.ColonyAPI {
	cfg, _ := colony.LoadConfig("")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	return &api.ColonyAPI{Svc: &colony.Service{Store: st, Config: cfg, Now: func() time.Time { return now }}}
}

// Every colony endpoint answers on an empty store with JSON, and rejects a
// bad window.
func TestColonyEndpointsEmptyStore(t *testing.T) {
	srv, _ := colonyServer(t)
	for _, p := range []string{
		"/api/v1/colony/tremble",
		"/api/v1/colony/tremble?window=2h",
		"/api/v1/colony/dance",
		"/api/v1/colony/handoffs?window=48h",
		"/api/v1/colony/roles?window=48h&bucket=24h",
		"/api/v1/colony/stigmergy",
		"/api/v1/colony/queenright",
		"/api/v1/colony/smoker",
		"/api/v1/colony/guard?bucket=6h",
		"/api/v1/colony/drift",
		"/api/v1/colony/bands",
		"/api/v1/colony/efficiency",
		"/api/v1/colony/stores",
		"/api/v1/colony/nuc",
		"/api/v1/colony/decisions",
		"/api/v1/colony/perils",
		"/api/v1/colony/incidents",
		"/api/v1/colony/hygiene",
		"/api/v1/colony/marginal",
		"/api/v1/colony/slack",
		"/api/v1/colony/exploration",
		"/api/v1/colony/parcels",
		"/api/v1/colony/damage",
		"/api/v1/colony/inspection",
		"/api/v1/colony/inspections",
	} {
		var v map[string]any
		if code := get(t, srv, p, &v); code != 200 {
			t.Errorf("%s: %d", p, code)
		}
	}
	if code := get(t, srv, "/api/v1/colony/tremble?window=nope", nil); code != 400 {
		t.Errorf("bad window: %d", code)
	}
	// Without a colony service the routes don't exist.
	st, _ := sqlite.Open(context.Background(), ":memory:")
	defer st.Close()
	plain := httptest.NewServer((&api.Server{Store: st}).Handler())
	defer plain.Close()
	if code := get(t, plain, "/api/v1/colony/tremble", nil); code != 404 {
		t.Errorf("no colony service: %d", code)
	}
}

func TestColonySmokerEndpoints(t *testing.T) {
	srv, _ := colonyServer(t)
	post := func(body string) (int, map[string]any) {
		resp, err := http.Post(srv.URL+"/api/v1/colony/smoker", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&v)
		return resp.StatusCode, v
	}
	code, w := post(`{"hosts":["gpu-box"],"reason":"model swap","duration":"30m"}`)
	if code != 201 || w["id"] == "" {
		t.Fatalf("open: %d %v", code, w)
	}
	if code, _ := post(`{"hosts":["gpu-box"]}`); code != 400 {
		t.Errorf("no duration: %d", code)
	}
	if code, _ := post(`{"hosts":["gpu-box"],"duration":"30m","by":"x"}`); code != 400 {
		t.Errorf("unknown field: %d", code)
	}
	var rep struct {
		Active []map[string]any
		Audit  []map[string]any
	}
	if get(t, srv, "/api/v1/colony/smoker", &rep); len(rep.Active) != 1 || len(rep.Audit) != 1 {
		t.Fatalf("list %+v", rep)
	}
	del := func(id string) int {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/colony/smoker/"+id, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := del(w["id"].(string)); c != 204 {
		t.Errorf("end: %d", c)
	}
	if c := del("smk_nope"); c != 404 {
		t.Errorf("unknown: %d", c)
	}
}

func TestColonyInspectionLogEndpoint(t *testing.T) {
	srv, _ := colonyServer(t)
	resp, err := http.Post(srv.URL+"/api/v1/colony/inspections", "application/json", strings.NewReader(`{"note":"first look"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("record: %d", resp.StatusCode)
	}
	var log struct{ Inspections []map[string]any }
	if get(t, srv, "/api/v1/colony/inspections", &log); len(log.Inspections) != 1 || log.Inspections[0]["note"] != "first look" {
		t.Fatalf("log %+v", log)
	}
	var rep struct {
		Tiles          []map[string]any
		LastInspection map[string]any `json:"last_inspection"`
	}
	if get(t, srv, "/api/v1/colony/inspection", &rep); len(rep.Tiles) != 8 || rep.LastInspection == nil {
		t.Fatalf("inspection %+v", rep)
	}
}
