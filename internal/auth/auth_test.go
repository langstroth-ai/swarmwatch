package auth_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

// stub stands in for the API mux: the routes the policy distinguishes.
func stub() http.Handler {
	mux := http.NewServeMux()
	ok := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code); _, _ = w.Write([]byte("{}")) }
	}
	mux.HandleFunc("GET /api/v1/healthz", ok(200))
	mux.HandleFunc("GET /api/v1/runs", ok(200))
	mux.HandleFunc("GET /api/v1/cost", ok(200))
	mux.HandleFunc("GET /api/v1/agents", ok(200))
	mux.HandleFunc("POST /api/v1/colony/smoker", ok(201))
	mux.HandleFunc("DELETE /api/v1/colony/smoker/{id}", ok(200))
	mux.HandleFunc("POST /api/v1/colony/inspections", ok(201))
	mux.HandleFunc("POST /api/v1/plan-windows", ok(200))
	mux.HandleFunc("PATCH /api/v1/billing-accounts/{id}", ok(200))
	mux.HandleFunc("POST /api/v1/billing-accounts/{id}/merge", ok(200))
	mux.HandleFunc("PUT /api/v1/cost-centers", ok(200))
	mux.HandleFunc("GET /metrics", ok(200))
	mux.HandleFunc("/", ok(200))
	return mux
}

// syncBuf is a goroutine-safe log sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

var (
	viewerTok = strings.Repeat("v", 40)
	editorTok = strings.Repeat("e", 40)
	adminTok  = strings.Repeat("a", 40)
	metricTok = strings.Repeat("m", 40)
)

type tokenEnv struct {
	srv  *httptest.Server
	a    *auth.Authenticator
	dir  string
	logs *syncBuf
	now  *time.Time
}

func writeTokens(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func newTokenEnv(t *testing.T, mut ...func(*auth.Config)) *tokenEnv {
	t.Helper()
	dir := t.TempDir()
	writeTokens(t, dir, map[string]string{
		"alice-viewer": "viewer:" + viewerTok,
		"bob-editor":   "editor:" + editorTok,
		"carol-admin":  "admin:" + adminTok,
	})
	logs := &syncBuf{}
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	env := &tokenEnv{dir: dir, logs: logs, now: &now}
	cfg := auth.Config{Mode: auth.ModeToken, TokensDir: dir, ActorKey: []byte("k"), MetricsToken: metricTok,
		Log: slog.New(slog.NewJSONHandler(logs, nil)), Now: func() time.Time { return *env.now }}
	for _, m := range mut {
		m(&cfg)
	}
	a, err := auth.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	env.a = a
	env.srv = httptest.NewServer(a.Wrap(stub()))
	t.Cleanup(env.srv.Close)
	return env
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// reply is a fully read response (its body is already closed).
type reply struct {
	StatusCode int
	Header     http.Header
	Body       io.Reader
	cookies    []*http.Cookie
}

func (r reply) Cookies() []*http.Cookie { return r.cookies }

func do(t *testing.T, method, u string, hdr map[string]string, body string) reply {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u, r)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header, Body: bytes.NewReader(b), cookies: resp.Cookies()}
}

func bearerHdr(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok}
}

// Every route, the UI and /metrics answer 401 without credentials; only
// the health probe and the login page are open.
func TestTokenModeUnauthenticatedIs401(t *testing.T) {
	env := newTokenEnv(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/runs"}, {"GET", "/api/v1/cost"}, {"GET", "/api/v1/agents"}, {"GET", "/metrics"},
		{"POST", "/api/v1/colony/smoker"}, {"PATCH", "/api/v1/billing-accounts/ba_1"}, {"PUT", "/api/v1/cost-centers"},
		{"GET", "/api/v1/auth/whoami"}, {"GET", "/api/v1/nope"},
	} {
		resp := do(t, c.method, env.srv.URL+c.path, nil, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s: %d, want 401", c.method, c.path, resp.StatusCode)
		}
		if resp.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s %s: no WWW-Authenticate", c.method, c.path)
		}
	}
	for _, tok := range []string{"wrong", viewerTok + "x", "", "Basic " + adminTok} {
		h := bearerHdr(tok)
		if strings.HasPrefix(tok, "Basic") {
			h = map[string]string{"Authorization": tok}
		}
		resp := do(t, "GET", env.srv.URL+"/api/v1/runs", h, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: %d, want 401", tok, resp.StatusCode)
		}
	}
	// A browser asking for a UI page goes to the login page.
	resp := do(t, "GET", env.srv.URL+"/runs?x=1", nil, "")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/auth/login?next=%2Fruns%3Fx%3D1" {
		t.Errorf("ui: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c := do(t, "GET", env.srv.URL+"/api/v1/healthz", nil, "").StatusCode; c != 200 {
		t.Errorf("healthz: %d", c)
	}
	if c := do(t, "GET", env.srv.URL+"/auth/login", nil, "").StatusCode; c != 200 {
		t.Errorf("login page: %d", c)
	}
}

// Roles: viewer reads, editor adds notes and mutes, admin changes billing
// and settings. A lower role gets 403, not 401.
func TestTokenModeRoles(t *testing.T) {
	env := newTokenEnv(t)
	cases := []struct {
		method, path string
		want         map[string]int // token -> status
	}{
		{"GET", "/api/v1/runs", map[string]int{viewerTok: 200, editorTok: 200, adminTok: 200}},
		{"GET", "/metrics", map[string]int{viewerTok: 200, editorTok: 200, adminTok: 200}},
		{"POST", "/api/v1/colony/smoker", map[string]int{viewerTok: 403, editorTok: 201, adminTok: 201}},
		{"DELETE", "/api/v1/colony/smoker/s1", map[string]int{viewerTok: 403, editorTok: 200, adminTok: 200}},
		{"POST", "/api/v1/colony/inspections", map[string]int{viewerTok: 403, editorTok: 201, adminTok: 201}},
		{"POST", "/api/v1/plan-windows", map[string]int{viewerTok: 403, editorTok: 403, adminTok: 200}}, // usage posts are admin-only
		{"PATCH", "/api/v1/billing-accounts/ba_1", map[string]int{viewerTok: 403, editorTok: 403, adminTok: 200}},
		{"POST", "/api/v1/billing-accounts/ba_1/merge", map[string]int{viewerTok: 403, editorTok: 403, adminTok: 200}},
		{"PUT", "/api/v1/cost-centers", map[string]int{viewerTok: 403, editorTok: 403, adminTok: 200}},
		// An unlisted write needs admin (fail closed).
		{"POST", "/api/v1/runs", map[string]int{viewerTok: 403, editorTok: 403}},
	}
	for _, c := range cases {
		for tok, want := range c.want {
			if got := do(t, c.method, env.srv.URL+c.path, bearerHdr(tok), "{}").StatusCode; got != want {
				t.Errorf("%s %s as %s: %d, want %d", c.method, c.path, tok[:1], got, want)
			}
		}
	}
}

func TestRequiredPolicy(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         auth.Role
	}{
		{"GET", "/api/v1/billing-accounts", auth.RoleViewer},
		{"POST", "/api/v1/colony/smoker", auth.RoleEditor},
		{"DELETE", "/api/v1/colony/smoker/x", auth.RoleEditor},
		{"DELETE", "/api/v1/colony/smoker/", auth.RoleAdmin},
		{"DELETE", "/api/v1/colony/smoker/x/y", auth.RoleAdmin},
		{"POST", "/api/v1/colony/smoker/", auth.RoleAdmin},
		{"PATCH", "/api/v1/billing-accounts/x", auth.RoleAdmin},
		{"POST", "/api/v1/something-new", auth.RoleAdmin},
	} {
		if got := auth.Required(c.method, c.path); got != c.want {
			t.Errorf("%s %s: %s, want %s", c.method, c.path, got, c.want)
		}
	}
}

// login posts the token form and returns the session cookie.
func login(t *testing.T, base, tok string) (reply, *http.Cookie) {
	t.Helper()
	resp := do(t, "POST", base+"/auth/login", map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		url.Values{"token": {tok}, "next": {"/cost"}}.Encode())
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie {
			return resp, c
		}
	}
	return resp, nil
}

func withCookie(c *http.Cookie, extra map[string]string) map[string]string {
	h := map[string]string{"Cookie": c.Name + "=" + c.Value}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

// The login form sets a server-side session cookie: HttpOnly, Secure,
// SameSite=Strict, __Host- scoped, and never the raw token.
func TestLoginSessionCookieFlags(t *testing.T) {
	env := newTokenEnv(t)
	resp, c := login(t, env.srv.URL, editorTok)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/cost" {
		t.Fatalf("login: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c == nil {
		t.Fatal("no session cookie")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie flags: %+v", c)
	}
	if !strings.HasPrefix(c.Name, "__Host-") {
		t.Errorf("cookie name %q lacks __Host-", c.Name)
	}
	if strings.Contains(c.Value, editorTok) || len(c.Value) < 40 {
		t.Errorf("cookie value %q is the token or too short", c.Value)
	}
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", withCookie(c, nil), "").StatusCode; got != 200 {
		t.Errorf("session read: %d", got)
	}
	// Session expiry: past the idle timeout the session is gone.
	*env.now = env.now.Add(2 * time.Hour)
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", withCookie(c, nil), "").StatusCode; got != 401 {
		t.Errorf("idle session: %d, want 401", got)
	}
	// Bad token: 401 and no cookie; an open redirect in next is neutralised.
	resp, c = login(t, env.srv.URL, "nope")
	if resp.StatusCode != http.StatusUnauthorized || c != nil {
		t.Errorf("bad login: %d %v", resp.StatusCode, c)
	}
	for _, next := range []string{"//evil.example/x", "/\\evil.example", "https://evil.example/", "javascript:alert(1)", "/auth/logout"} {
		if got := auth.SafeNext(next); got != "/" {
			t.Errorf("SafeNext(%q) = %q", next, got)
		}
	}
	if got := auth.SafeNext("/runs/abc#x"); got != "/runs/abc#x" {
		t.Errorf("SafeNext local: %q", got)
	}
}

// Cookie sessions are ambient credentials: every state-changing request
// on one needs the session's CSRF token. Bearer requests do not.
func TestSessionWritesNeedCSRFToken(t *testing.T) {
	env := newTokenEnv(t)
	_, c := login(t, env.srv.URL, editorTok)
	resp := do(t, "GET", env.srv.URL+"/api/v1/auth/whoami", withCookie(c, nil), "")
	var who struct {
		Role, CSRF string
	}
	if err := jsonDecode(resp.Body, &who); err != nil || who.Role != "editor" || len(who.CSRF) < 32 {
		t.Fatalf("whoami: %v %+v", err, who)
	}
	if got := do(t, "POST", env.srv.URL+"/api/v1/colony/smoker", withCookie(c, nil), "{}").StatusCode; got != 403 {
		t.Errorf("no csrf: %d, want 403", got)
	}
	if got := do(t, "POST", env.srv.URL+"/api/v1/colony/smoker", withCookie(c, map[string]string{"X-CSRF-Token": "wrong"}), "{}").StatusCode; got != 403 {
		t.Errorf("wrong csrf: %d, want 403", got)
	}
	if got := do(t, "POST", env.srv.URL+"/api/v1/colony/smoker", withCookie(c, map[string]string{"X-CSRF-Token": who.CSRF}), "{}").StatusCode; got != 201 {
		t.Errorf("right csrf: %d, want 201", got)
	}
	if got := do(t, "POST", env.srv.URL+"/api/v1/colony/smoker", bearerHdr(editorTok), "{}").StatusCode; got != 201 {
		t.Errorf("bearer without csrf: %d, want 201", got)
	}
	// Logout needs the CSRF token too, then the session is dead.
	if got := do(t, "POST", env.srv.URL+"/auth/logout", withCookie(c, nil), "").StatusCode; got != 403 {
		t.Errorf("logout without csrf: %d, want 403", got)
	}
	resp = do(t, "POST", env.srv.URL+"/auth/logout", withCookie(c, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}),
		url.Values{"csrf": {who.CSRF}}.Encode())
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("logout: %d", resp.StatusCode)
	}
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", withCookie(c, nil), "").StatusCode; got != 401 {
		t.Errorf("after logout: %d, want 401", got)
	}
}

// Deleting a token file and reloading revokes the token and every session
// created from it; a demotion applies to live sessions at once.
func TestTokenRevocationViaReload(t *testing.T) {
	env := newTokenEnv(t)
	_, c := login(t, env.srv.URL, editorTok)
	_, adminSess := login(t, env.srv.URL, adminTok)
	if err := os.Remove(filepath.Join(env.dir, "bob-editor")); err != nil {
		t.Fatal(err)
	}
	writeTokens(t, env.dir, map[string]string{"carol-admin": "viewer:" + adminTok, "junk": "root:" + strings.Repeat("j", 40)})
	if err := env.a.ReloadTokens(); err != nil {
		t.Fatal(err)
	}
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", bearerHdr(editorTok), "").StatusCode; got != 401 {
		t.Errorf("revoked bearer: %d, want 401", got)
	}
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", withCookie(c, nil), "").StatusCode; got != 401 {
		t.Errorf("session of revoked token: %d, want 401", got)
	}
	if got := do(t, "PUT", env.srv.URL+"/api/v1/cost-centers", bearerHdr(adminTok), "{}").StatusCode; got != 403 {
		t.Errorf("demoted bearer: %d, want 403", got)
	}
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", withCookie(adminSess, nil), "").StatusCode; got != 200 {
		t.Errorf("demoted session read: %d, want 200", got)
	}
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", bearerHdr(viewerTok), "").StatusCode; got != 200 {
		t.Errorf("untouched token: %d, want 200", got)
	}
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", bearerHdr(strings.Repeat("j", 40)), "").StatusCode; got != 401 {
		t.Errorf("token with a bad role: %d, want 401", got)
	}
}

// Malformed token files are refused: short tokens, unknown roles, no role.
func TestTokenFileValidation(t *testing.T) {
	dir := t.TempDir()
	writeTokens(t, dir, map[string]string{"short": "admin:abc", "norole": adminTok, "bad": "root:" + adminTok})
	if _, err := auth.New(auth.Config{Mode: auth.ModeToken, TokensDir: dir, ActorKey: []byte("k")}); err == nil {
		t.Error("a directory without valid tokens was accepted")
	}
	if _, err := auth.New(auth.Config{Mode: auth.ModeToken, ActorKey: []byte("k")}); err == nil {
		t.Error("token mode without a directory was accepted")
	}
}

// Login attempts are rate-limited per client: brute force gets 429.
func TestLoginRateLimit(t *testing.T) {
	env := newTokenEnv(t)
	var last reply
	for range 12 {
		last, _ = login(t, env.srv.URL, "guess")
	}
	if last.StatusCode != http.StatusTooManyRequests || last.Header.Get("Retry-After") == "" {
		t.Fatalf("after 12 attempts: %d, Retry-After %q", last.StatusCode, last.Header.Get("Retry-After"))
	}
	// Even the right token waits out the limit.
	if resp, _ := login(t, env.srv.URL, adminTok); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("right token while limited: %d", resp.StatusCode)
	}
	*env.now = env.now.Add(time.Minute)
	if resp, c := login(t, env.srv.URL, adminTok); resp.StatusCode != http.StatusSeeOther || c == nil {
		t.Errorf("after the window: %d", resp.StatusCode)
	}
}

// The metrics token reads /metrics only.
func TestMetricsToken(t *testing.T) {
	env := newTokenEnv(t)
	if got := do(t, "GET", env.srv.URL+"/metrics", bearerHdr(metricTok), "").StatusCode; got != 200 {
		t.Errorf("metrics token on /metrics: %d", got)
	}
	for _, p := range []string{"/api/v1/runs", "/api/v1/auth/whoami", "/"} {
		if got := do(t, "GET", env.srv.URL+p, bearerHdr(metricTok), "").StatusCode; got != 401 {
			t.Errorf("metrics token on %s: %d, want 401", p, got)
		}
	}
	// In mode none a configured metrics token guards /metrics, nothing else.
	a, err := auth.New(auth.Config{Mode: auth.ModeNone, MetricsToken: metricTok})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Wrap(stub()))
	defer srv.Close()
	if got := do(t, "GET", srv.URL+"/metrics", nil, "").StatusCode; got != 401 {
		t.Errorf("none, no metrics token: %d", got)
	}
	if got := do(t, "GET", srv.URL+"/metrics", bearerHdr(metricTok), "").StatusCode; got != 200 {
		t.Errorf("none, metrics token: %d", got)
	}
	if got := do(t, "GET", srv.URL+"/api/v1/runs", nil, "").StatusCode; got != 200 {
		t.Errorf("none, reads: %d", got)
	}
}

// Writes are audited with a pseudonymous actor, never the token's name or
// the token itself, and never the body.
func TestAuditLogIsPseudonymous(t *testing.T) {
	env := newTokenEnv(t)
	do(t, "POST", env.srv.URL+"/api/v1/colony/smoker", bearerHdr(editorTok), `{"reason":"secret-reason"}`)
	do(t, "PUT", env.srv.URL+"/api/v1/cost-centers", bearerHdr(editorTok), "{}")
	login(t, env.srv.URL, "wrong-guess")
	logs := env.logs.String()
	for _, want := range []string{`"msg":"audit"`, `"path":"/api/v1/colony/smoker"`, `"status":201`, `"actor":"act_`,
		`"event":"denied"`, `"status":403`, `"event":"login-failed"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("audit log lacks %s:\n%s", want, logs)
		}
	}
	for _, leak := range []string{"bob-editor", editorTok, "secret-reason", "wrong-guess"} {
		if strings.Contains(logs, leak) {
			t.Errorf("audit log leaks %q", leak)
		}
	}
}

func TestCheckListener(t *testing.T) {
	if err := auth.CheckListener(auth.ModeNone, false, false); err == nil {
		t.Error("none on a non-loopback listener was allowed")
	}
	for _, c := range []struct {
		m             auth.Mode
		loop, allowed bool
	}{{auth.ModeNone, true, false}, {auth.ModeNone, false, true}, {auth.ModeToken, false, false}, {auth.ModeOIDC, false, false}} {
		if err := auth.CheckListener(c.m, c.loop, c.allowed); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func jsonDecode(r io.Reader, v any) error { return json.NewDecoder(r).Decode(v) }

// The login limit must neither be dodged by rotating addresses inside one
// IPv6 /64 (one customer's allocation) nor let attackers spread over many
// addresses lock everyone else out of signing in.
func TestLoginRateLimitAddressing(t *testing.T) {
	env := newTokenEnv(t, func(c *auth.Config) {
		c.TrustedProxies, _ = auth.ParseCIDRs("127.0.0.1, ::1")
	})
	attempt := func(client, tok string) int {
		return do(t, "POST", env.srv.URL+"/auth/login", map[string]string{
			"Content-Type": "application/x-www-form-urlencoded", "X-Forwarded-For": client,
		}, url.Values{"token": {tok}}.Encode()).StatusCode
	}
	limited := 0
	for i := range 30 {
		if attempt(fmt.Sprintf("2001:db8:1:2::%x", i+1), "guess") == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited == 0 {
		t.Error("30 guesses from one IPv6 /64 were never rate limited")
	}
	// 200 guessers, each from its own IPv4 address and within its own limit.
	for i := range 200 {
		attempt(fmt.Sprintf("198.51.%d.%d", i/250, i%250+1), "guess")
	}
	if got := attempt("203.0.113.50", adminTok); got != http.StatusSeeOther {
		t.Errorf("an unrelated user signing in after a distributed guessing run: %d, want 303", got)
	}
}

// A token file holds exactly one <role>:<token>. Whitespace around the
// token is trimmed; whitespace or control characters inside it (a second
// line, an operator's attempt at two principals in one file) reject the
// file rather than minting one odd principal whose "token" spans lines.
func TestTokenFileOnePrincipal(t *testing.T) {
	dir := t.TempDir()
	writeTokens(t, dir, map[string]string{"two-lines": "viewer:" + viewerTok + "\nadmin:" + adminTok})
	if _, err := auth.New(auth.Config{Mode: auth.ModeToken, TokensDir: dir, ActorKey: []byte("k")}); err == nil {
		t.Error("a file with two role:token lines was accepted")
	}
	dir = t.TempDir()
	writeTokens(t, dir, map[string]string{"spaced": " editor : " + editorTok + " "})
	a, err := auth.New(auth.Config{Mode: auth.ModeToken, TokensDir: dir, ActorKey: []byte("k")})
	if err != nil {
		t.Fatalf("spaced file: %v", err)
	}
	srv := httptest.NewServer(a.Wrap(stub()))
	defer srv.Close()
	if got := do(t, "GET", srv.URL+"/api/v1/runs", bearerHdr(editorTok), "").StatusCode; got != 200 {
		t.Errorf("token from a file with spaces around it: %d, want 200", got)
	}
}

// Guessing API tokens is slowed down: after 20 wrong bearer tokens a
// client gets 429 before its token is looked at, until the bucket refills.
func TestWrongBearerTokensAreRateLimited(t *testing.T) {
	env := newTokenEnv(t)
	wrong := map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 40)}
	right := map[string]string{"Authorization": "Bearer " + viewerTok}
	for i := range 20 {
		if got := do(t, "GET", env.srv.URL+"/api/v1/runs", wrong, "").StatusCode; got != http.StatusUnauthorized {
			t.Fatalf("wrong token %d: %d", i, got)
		}
	}
	r := do(t, "GET", env.srv.URL+"/api/v1/runs", right, "")
	if r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" {
		t.Fatalf("after 20 failures: %d (Retry-After %q), want 429", r.StatusCode, r.Header.Get("Retry-After"))
	}
	*env.now = env.now.Add(time.Minute)
	if got := do(t, "GET", env.srv.URL+"/api/v1/runs", right, "").StatusCode; got != http.StatusOK {
		t.Errorf("after the bucket refilled: %d", got)
	}
}
