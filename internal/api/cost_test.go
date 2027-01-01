package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func costServer(t *testing.T) (*httptest.Server, *sqlite.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, err := cost.ParseConfig([]byte(`{"plans":[{"id":"claude-max","price_usd":100,"windows":[{"name":"five_hour","unit":"percent"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	pol := redact.Policy{Salt: "test"}
	w, err := ledger.New(st, nil, cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := pipeline.New(ledger.Hook(st, w), pol, nil)
	b := testfixtures.Load(t, testfixtures.ClaudeCodeTwoSubagents)
	session := ""
	for i := range b.Events {
		b.Events[i].Attributes["organization.id"] = "org-raw-api-test"
		session = b.Events[i].SessionID
	}
	if err := p.Write(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	prices, _ := cfg.BuildPriceTable()
	srv := httptest.NewServer((&api.Server{Store: st, Version: "test",
		Cost: &api.CostAPI{Store: st, Config: cfg, Prices: prices, Writer: w}}).Handler())
	t.Cleanup(srv.Close)
	return srv, st, session
}

func send(t *testing.T, method, url, ctype string, body any, hdr map[string]string) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, r)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

var hex64 = regexp.MustCompile(`[0-9a-f]{64}`)

func TestCostEndpoints(t *testing.T) {
	srv, st, session := costServer(t)
	ctx := context.Background()

	var rep ledger.Report
	if code := get(t, srv, "/api/v1/cost?group_by=agent,billing_model&from=2026-01-01T00:00:00Z", &rep); code != 200 {
		t.Fatalf("cost: %d", code)
	}
	if len(rep.Groups) < 2 || rep.Totals.MeteredUSD <= 0 || rep.Totals.Calls == 0 {
		t.Errorf("report %+v", rep.Totals)
	}
	if code := get(t, srv, "/api/v1/cost?group_by=planet", nil); code != 400 {
		t.Errorf("bad group_by: %d", code)
	}
	var recs struct{ Records []json.RawMessage }
	if code := get(t, srv, "/api/v1/cost/records?limit=5", &recs); code != 200 || len(recs.Records) != 5 {
		t.Errorf("records: %d %d", code, len(recs.Records))
	}

	// Accounts: label or ba_ prefix only, never an identifier hash.
	code, body := send(t, "GET", srv.URL+"/api/v1/billing-accounts", "", nil, nil)
	if code != 200 || hex64.Match(body) || strings.Contains(string(body), "org-raw-api-test") {
		t.Fatalf("accounts: %d %s", code, body)
	}
	var accts struct {
		Accounts []struct {
			ID, Display, Label string
			Identifiers        []map[string]any
		}
	}
	_ = json.Unmarshal(body, &accts)
	if len(accts.Accounts) != 1 || !strings.HasPrefix(accts.Accounts[0].Display, "ba_") || len(accts.Accounts[0].Identifiers) != 1 {
		t.Fatalf("accounts %+v", accts)
	}
	id := accts.Accounts[0].ID

	// Writes need JSON and must not be cross-site.
	patch := map[string]any{"label": "Personal Max", "kind": "subscription-plan", "plan": "claude-max"}
	if code, _ := send(t, "PATCH", srv.URL+"/api/v1/billing-accounts/"+id, "text/plain", patch, nil); code != 415 {
		t.Errorf("text/plain patch: %d", code)
	}
	if code, _ := send(t, "PATCH", srv.URL+"/api/v1/billing-accounts/"+id, "application/json", patch, map[string]string{"Origin": "https://evil.example"}); code != 403 {
		t.Errorf("cross-origin patch: %d", code)
	}
	if code, _ := send(t, "PATCH", srv.URL+"/api/v1/billing-accounts/"+id, "application/json", patch, map[string]string{"Sec-Fetch-Site": "cross-site"}); code != 403 {
		t.Errorf("cross-site patch: %d", code)
	}
	if code, _ := send(t, "PATCH", srv.URL+"/api/v1/billing-accounts/"+id, "application/json", map[string]any{"kind": "free"}, nil); code != 400 {
		t.Errorf("bad kind: %d", code)
	}
	if code, _ := send(t, "PATCH", srv.URL+"/api/v1/billing-accounts/"+id, "application/json", map[string]any{"plan": "nope"}, nil); code != 400 {
		t.Errorf("unknown plan: %d", code)
	}
	if code, body := send(t, "PATCH", srv.URL+"/api/v1/billing-accounts/"+id, "application/json", patch, nil); code != 200 || !strings.Contains(string(body), "Personal Max") {
		t.Fatalf("patch: %d %s", code, body)
	}
	if code, _ := send(t, "PATCH", srv.URL+"/api/v1/billing-accounts/ba_nope", "application/json", patch, nil); code != 404 {
		t.Errorf("missing account: %d", code)
	}
	if code, _ := send(t, "POST", srv.URL+"/api/v1/billing-accounts/"+id+"/merge", "application/json", map[string]string{"into": id}, nil); code != 400 {
		t.Errorf("self merge: %d", code)
	}

	// Cost centres.
	rule := map[string]string{"kind": "account", "value": "Personal Max", "cost_center": "Home"}
	if code, body := send(t, "PUT", srv.URL+"/api/v1/cost-centers", "application/json", rule, nil); code != 200 || !strings.Contains(string(body), "Home") {
		t.Errorf("cost centre: %d %s", code, body)
	}
	if code, _ := send(t, "PUT", srv.URL+"/api/v1/cost-centers", "application/json", map[string]string{"kind": "planet", "value": "x", "cost_center": "y"}, nil); code != 400 {
		t.Errorf("bad rule: %d", code)
	}

	// Status-line plan windows: recorded once (deduped), attributed to the
	// session's billing account, with a runway forecast.
	resets := time.Now().Add(3 * time.Hour).Unix()
	post := api.PlanWindowPost{SessionID: session, Windows: []api.PlanWindowReport{{Window: "five_hour", UsedPercentage: 23.5, ResetsAt: resets}}}
	for i, want := range []string{`"recorded": 1`, `"recorded": 0`} {
		code, body := send(t, "POST", srv.URL+"/api/v1/plan-windows", "application/json", post, nil)
		if code != 200 || !strings.Contains(string(body), want) {
			t.Errorf("post %d: %d %s", i, code, body)
		}
	}
	var ws struct{ Windows []ledger.WindowStatus }
	if code := get(t, srv, "/api/v1/plan-windows", &ws); code != 200 || len(ws.Windows) != 1 {
		t.Fatalf("windows: %d %+v", code, ws)
	}
	if w := ws.Windows[0]; w.Account != "Personal Max" || w.Plan != "claude-max" || w.UsedRatio != 0.235 || w.ResetsAt.Unix() != resets {
		t.Errorf("window %+v", w)
	}
	samples, _ := st.PlanSamples(ctx, time.Time{}, time.Time{})
	if len(samples) != 1 {
		t.Errorf("samples %d", len(samples))
	}

	var pr struct {
		Seed   cost.SeedInfo
		Lookup struct{ Found bool }
	}
	if code := get(t, srv, "/api/v1/prices?model=claude-haiku-5-5", &pr); code != 200 || !pr.Lookup.Found || pr.Seed.Commit == "" {
		t.Errorf("prices: %d %+v", code, pr)
	}
}
