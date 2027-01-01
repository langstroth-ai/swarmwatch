package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
)

// A web page the operator visits must not be able to change state through
// the API with a cross-site form or fetch (CSRF): opening a smoker window
// mutes alerts, so a drive-by page could silence alerting.
func TestWriteEndpointsRejectCrossSiteRequests(t *testing.T) {
	srv, _ := colonyServer(t)
	body := `{"hosts":["gpu-box"],"reason":"x","duration":"30m"}`
	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"sec-fetch-site cross-site", map[string]string{"Sec-Fetch-Site": "cross-site", "Content-Type": "text/plain"}},
		{"foreign origin", map[string]string{"Origin": "https://evil.example", "Content-Type": "text/plain"}},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/colony/smoker", strings.NewReader(body))
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", c.name, resp.StatusCode)
		}
	}
	// Same-origin and non-browser clients still work.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/colony/smoker", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("same-origin: status %d, want 201", resp.StatusCode)
	}
}

// DNS rebinding: a page on evil.example whose name re-resolves to 127.0.0.1
// becomes same-origin with a loopback-bound API and could read every run,
// agent and cost row. A loopback listener must only answer loopback Host
// names.
func TestLoopbackHostGuardBlocksRebinding(t *testing.T) {
	srv, _ := colonyServer(t)
	srv.Config.Handler = api.RequireLoopbackHost(srv.Config.Handler)
	for host, want := range map[string]int{
		"evil.example:7317": http.StatusMisdirectedRequest,
		"evil.example":      http.StatusMisdirectedRequest,
		"localhost:7317":    http.StatusOK,
		"127.0.0.1:7317":    http.StatusOK,
		"[::1]:7317":        http.StatusOK,
	} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/healthz", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("Host %q: status %d, want %d", host, resp.StatusCode, want)
		}
	}
}

// Off loopback the API is reachable by other hosts or pods (the Helm chart
// listens on 0.0.0.0). Non-browser clients pass the CSRF check, so writes
// (smoker windows mute alerts; billing merges; plan windows) need a token
// there: without one they are refused, with one they need the bearer.
func TestWritesNeedTokenOffLoopback(t *testing.T) {
	srv, st := colonyServer(t)
	body := `{"hosts":["gpu-box"],"reason":"x","duration":"30m"}`
	try := func(h http.Handler, auth string) int {
		srv.Config.Handler = h
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/colony/smoker", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	base := func(token string, remote bool) http.Handler {
		s := &api.Server{Store: st, Colony: colonyAPI(st), WriteToken: token, RequireWriteToken: remote}
		return s.Handler()
	}
	if c := try(base("", true), ""); c != http.StatusForbidden {
		t.Errorf("remote, no token configured: %d, want 403", c)
	}
	if c := try(base("s3cret", true), ""); c != http.StatusUnauthorized {
		t.Errorf("remote, missing bearer: %d, want 401", c)
	}
	if c := try(base("s3cret", true), "Bearer wrong"); c != http.StatusUnauthorized {
		t.Errorf("remote, wrong bearer: %d, want 401", c)
	}
	if c := try(base("s3cret", true), "Bearer s3cret"); c != http.StatusCreated {
		t.Errorf("remote, right bearer: %d, want 201", c)
	}
	if c := try(base("", false), ""); c != http.StatusCreated {
		t.Errorf("loopback, no token: %d, want 201", c)
	}
	// Reads stay open (the UI is read-only and has no login).
	srv.Config.Handler = base("s3cret", true)
	if c := get(t, srv, "/api/v1/colony/smoker", nil); c != http.StatusOK {
		t.Errorf("read with token configured: %d", c)
	}
}

// Agent, model and tool names and alert labels are attacker-controlled. The
// UI escapes them (React), and a strict Content-Security-Policy keeps any
// future slip from running script or exfiltrating.
func TestContentSecurityPolicy(t *testing.T) {
	srv, _ := colonyServer(t)
	for _, path := range []string{"/", "/api/v1/healthz"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		csp := resp.Header.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self'", "object-src 'none'", "frame-ancestors 'none'", "base-uri 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", path, csp, want)
			}
		}
	}
}

// Write endpoints store strings verbatim and are open on loopback. Every
// stored string is bounded, so a local client cannot bloat the database
// or the in-memory dedupe map with megabyte "names".
func TestWriteInputsAreBounded(t *testing.T) {
	srv, st, _ := costServer(t)
	accts, err := st.BillingAccounts(context.Background())
	if err != nil || len(accts) == 0 {
		t.Fatalf("accounts: %v %d", err, len(accts))
	}
	big := strings.Repeat("x", 10_000)
	cases := []struct {
		method, path string
		body         any
	}{
		{http.MethodPatch, "/api/v1/billing-accounts/" + accts[0].ID, map[string]any{"price_source": big}},
		{http.MethodPut, "/api/v1/cost-centers", map[string]any{"kind": "agent", "value": big, "cost_center": "c"}},
		{http.MethodPut, "/api/v1/cost-centers", map[string]any{"kind": "agent", "value": "a", "cost_center": big}},
		{http.MethodPost, "/api/v1/plan-windows", map[string]any{"runtime": big, "session_id": "s",
			"windows": []map[string]any{{"window": "five_hour", "used_percentage": 10}}}},
	}
	for _, c := range cases {
		if code, body := send(t, c.method, srv.URL+c.path, "application/json", c.body, nil); code != http.StatusBadRequest {
			t.Errorf("%s %s: %d %s, want 400", c.method, c.path, code, body)
		}
	}
}

// ?window= / ?bucket= are parsed as Go durations. A tiny bucket over a
// wide window asks for trillions of buckets: one GET would exhaust memory
// (a fatal error net/http cannot recover) or spin the CPU. The bucket count
// is bounded and over-wide requests are refused.
func TestBucketCountBounded(t *testing.T) {
	srv, _ := colonyServer(t)
	cl := &http.Client{Timeout: 5 * time.Second}
	for _, path := range []string{
		"/api/v1/colony/guard?window=24h&bucket=1ns",
		"/api/v1/colony/roles?window=24h&bucket=1ns",
		"/api/v1/colony/guard?window=2000000h",
		"/api/v1/colony/dance?window=2000000h",
	} {
		resp, err := cl.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", path, resp.StatusCode)
		}
	}
}
