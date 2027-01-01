package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

// End to end through the real routes: in token mode every API route, the
// UI and /metrics need a principal, roles gate the writes, and the old
// -api-token rule does not apply.
func TestAuthTokenModeOnRealRoutes(t *testing.T) {
	_, st := colonyServer(t)
	dir := t.TempDir()
	viewer, editor := strings.Repeat("v", 32), strings.Repeat("e", 32)
	for name, body := range map[string]string{"v": "viewer:" + viewer, "e": "editor:" + editor} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := auth.New(auth.Config{Mode: auth.ModeToken, TokensDir: dir, ActorKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("up 1\n")) })
	srv := httptest.NewServer((&api.Server{Store: st, Colony: colonyAPI(st), Version: "v9", Auth: a, Metrics: metrics,
		RequireWriteToken: true}).Handler())
	defer srv.Close()

	call := func(method, path, tok, body string) int {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, p := range []string{"/api/v1/runs", "/api/v1/colony/smoker", "/api/v1/agents", "/metrics", "/api/v1/alerts"} {
		if c := call("GET", p, "", ""); c != 401 {
			t.Errorf("GET %s unauthenticated: %d, want 401", p, c)
		}
		if c := call("GET", p, viewer, ""); c != 200 {
			t.Errorf("GET %s as viewer: %d, want 200", p, c)
		}
	}
	if c := call("GET", "/", "", ""); c != http.StatusFound {
		t.Errorf("UI unauthenticated: %d, want 302 to login", c)
	}
	smoker := `{"hosts":["gpu-box"],"reason":"x","duration":"30m"}`
	if c := call("POST", "/api/v1/colony/smoker", viewer, smoker); c != 403 {
		t.Errorf("viewer smoker: %d, want 403", c)
	}
	if c := call("POST", "/api/v1/colony/smoker", editor, smoker); c != 201 {
		t.Errorf("editor smoker: %d, want 201", c)
	}
	// The health probe stays open but hides the version from strangers.
	resp, err := http.Get(srv.URL + "/api/v1/healthz")
	if err != nil {
		t.Fatal(err)
	}
	var h map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&h)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || h["version"] != "" || h["status"] != "ok" {
		t.Errorf("healthz unauthenticated: %d %v", resp.StatusCode, h)
	}
	// Security headers cover the login page too.
	resp, err = http.Get(srv.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("login page CSP: %q", resp.Header.Get("Content-Security-Policy"))
	}
	// A cross-site form post to the login page is refused (login CSRF).
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/auth/login", strings.NewReader("token="+editor))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site login: %d, want 403", resp.StatusCode)
	}
}
