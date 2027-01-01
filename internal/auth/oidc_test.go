package auth_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

// fakeIssuer is a local OIDC provider: discovery, JWKS, and a token
// endpoint that checks the PKCE verifier and issues whatever ID token the
// test arranges. It never talks to a real provider.
type fakeIssuer struct {
	srv   *httptest.Server
	rsa   *rsa.PrivateKey
	ec    *ecdsa.PrivateKey // published in the JWKS too, for the alg allow-list test
	mu    sync.Mutex
	codes map[string]string // code -> PKCE challenge
	// mint customises the ID token for the next exchange.
	mint func(claims map[string]any) (alg string)
	now  time.Time
	// jwksHits and discoveryHits count fetches of the JWKS and discovery
	// documents; discoveryDown makes discovery answer 503.
	jwksHits, discoveryHits atomic.Int64
	discoveryDown           atomic.Bool
}

func newFakeIssuer(t *testing.T) *fakeIssuer {
	t.Helper()
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIssuer{rsa: rk, ec: ek, codes: map[string]string{}, now: time.Now()}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		f.discoveryHits.Add(1)
		if f.discoveryDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks",
			"end_session_endpoint":                  f.srv.URL + "/logout",
			"id_token_signing_alg_values_supported": []string{"RS256", "ES256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		f.jwksHits.Add(1)
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &rk.PublicKey, KeyID: "rsa", Algorithm: "RS256", Use: "sig"},
			{Key: &ek.PublicKey, KeyID: "ec", Algorithm: "ES256", Use: "sig"},
		}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		challenge, ok := f.codes[r.PostForm.Get("code")]
		delete(f.codes, r.PostForm.Get("code"))
		mint := f.mint
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		claims := f.claims("alice", "swarmwatch")
		alg := "RS256"
		if mint != nil {
			alg = mint(claims)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer",
			"expires_in": 300, "id_token": f.sign(t, alg, claims)})
	})
	return f
}

func (f *fakeIssuer) claims(sub, aud string) map[string]any {
	return map[string]any{"iss": f.srv.URL, "sub": sub, "aud": aud, "iat": f.now.Unix(),
		"exp": f.now.Add(time.Hour).Unix(), "groups": []string{"sw-editors"}}
}

func (f *fakeIssuer) sign(t *testing.T, alg string, claims map[string]any) string {
	t.Helper()
	var key jose.SigningKey
	switch alg {
	case "RS256":
		key = jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: f.rsa, KeyID: "rsa"}}
	case "ES256":
		key = jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: f.ec, KeyID: "ec"}}
	case "HS256":
		key = jose.SigningKey{Algorithm: jose.HS256, Key: []byte(strings.Repeat("s", 32))}
	case "none":
		h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
		b, _ := json.Marshal(claims)
		return h + "." + base64.RawURLEncoding.EncodeToString(b) + "."
	}
	s, err := jose.NewSigner(key, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(claims)
	obj, err := s.Sign(b)
	if err != nil {
		t.Fatal(err)
	}
	out, err := obj.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type oidcEnv struct {
	idp  *fakeIssuer
	srv  *httptest.Server
	logs *syncBuf
}

func newOIDCEnv(t *testing.T, mut ...func(*auth.Config)) *oidcEnv {
	t.Helper()
	idp := newFakeIssuer(t)
	logs := &syncBuf{}
	cfg := auth.Config{Mode: auth.ModeOIDC, ActorKey: []byte("k"), Log: slog.New(slog.NewJSONHandler(logs, nil)),
		OIDC: auth.OIDCConfig{Issuer: idp.srv.URL, ClientID: "swarmwatch", ClientSecret: "client-secret",
			RedirectURL: "http://127.0.0.1:7317/auth/callback", Algs: []string{"RS256"},
			Audiences: []string{"swarmwatch", "swarmwatch-automation"}},
		Roles: auth.RoleMapping{Claim: "groups", Admin: []string{"sw-admins"}, Editor: []string{"sw-editors"},
			Viewer: []string{"sw-viewers"}}}
	for _, m := range mut {
		m(&cfg)
	}
	a, err := auth.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Wrap(stub()))
	t.Cleanup(srv.Close)
	return &oidcEnv{idp: idp, srv: srv, logs: logs}
}

// begin starts a login and returns the authorize URL's query and the flow
// cookie.
func (e *oidcEnv) begin(t *testing.T) (url.Values, *http.Cookie) {
	t.Helper()
	resp := do(t, "GET", e.srv.URL+"/auth/login?next=/agents", nil, "")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(u.String(), e.idp.srv.URL+"/authorize") {
		t.Fatalf("authorize URL %q", resp.Header.Get("Location"))
	}
	var flow *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "__Host-swarmwatch-oidc" {
			flow = c
		}
	}
	if flow == nil || !flow.HttpOnly || !flow.Secure || flow.SameSite != http.SameSiteLaxMode {
		t.Fatalf("flow cookie: %+v", flow)
	}
	return u.Query(), flow
}

// finish has the IdP issue a code for q and calls back with it.
func (e *oidcEnv) finish(t *testing.T, q url.Values, flow *http.Cookie, state string) reply {
	t.Helper()
	code := "code-" + q.Get("state")[:8]
	e.idp.mu.Lock()
	e.idp.codes[code] = q.Get("code_challenge")
	e.idp.mu.Unlock()
	hdr := map[string]string{}
	if flow != nil {
		hdr["Cookie"] = flow.Name + "=" + flow.Value
	}
	return do(t, "GET", e.srv.URL+"/auth/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), hdr, "")
}

func sessionOf(resp reply) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie && c.Value != "" {
			return c
		}
	}
	return nil
}

// mint sets how the IdP builds the next ID token.
func (e *oidcEnv) mint(f func(c map[string]any) string) {
	e.idp.mu.Lock()
	e.idp.mint = f
	e.idp.mu.Unlock()
}

func TestOIDCLoginFlow(t *testing.T) {
	e := newOIDCEnv(t)
	q, flow := e.begin(t)
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" ||
		q.Get("state") == "" || q.Get("client_id") != "swarmwatch" || !strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("authorize query: %v", q)
	}
	e.mint(func(c map[string]any) string { c["nonce"] = q.Get("nonce"); return "RS256" })
	resp := e.finish(t, q, flow, q.Get("state"))
	c := sessionOf(resp)
	if resp.StatusCode != http.StatusOK || c == nil {
		t.Fatalf("callback: %d %v", resp.StatusCode, c)
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("session cookie flags: %+v", c)
	}
	var who struct{ Role, CSRF string }
	if err := jsonDecode(do(t, "GET", e.srv.URL+"/api/v1/auth/whoami", withCookie(c, nil), "").Body, &who); err != nil || who.Role != "editor" {
		t.Fatalf("whoami: %v %+v", err, who)
	}
	if got := do(t, "PUT", e.srv.URL+"/api/v1/cost-centers", withCookie(c, map[string]string{"X-CSRF-Token": who.CSRF}), "{}").StatusCode; got != 403 {
		t.Errorf("editor on admin route: %d", got)
	}
	// The flow is single-use: replaying the callback fails.
	if got := e.finish(t, q, flow, q.Get("state")).StatusCode; got != 400 {
		t.Errorf("replayed state: %d, want 400", got)
	}
	// Logout ends the session and goes to the IdP's end_session_endpoint.
	resp = do(t, "POST", e.srv.URL+"/auth/logout", withCookie(c, map[string]string{"X-CSRF-Token": who.CSRF}), "")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), e.idp.srv.URL+"/logout?") ||
		!strings.Contains(resp.Header.Get("Location"), "id_token_hint=") {
		t.Errorf("logout: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := do(t, "GET", e.srv.URL+"/api/v1/runs", withCookie(c, nil), "").StatusCode; got != 401 {
		t.Errorf("after logout: %d", got)
	}
	if strings.Contains(e.logs.String(), "alice") {
		t.Error("audit log holds the raw subject")
	}
}

func TestOIDCStateMismatch(t *testing.T) {
	e := newOIDCEnv(t)
	q, flow := e.begin(t)
	e.mint(func(c map[string]any) string { c["nonce"] = q.Get("nonce"); return "RS256" })
	// No flow cookie (another browser), a different cookie, an unknown state.
	if resp := e.finish(t, q, nil, q.Get("state")); resp.StatusCode != http.StatusBadRequest || sessionOf(resp) != nil {
		t.Errorf("no cookie: %d", resp.StatusCode)
	}
	q2, flow2 := e.begin(t)
	if resp := e.finish(t, q, flow2, q.Get("state")); resp.StatusCode != http.StatusBadRequest || sessionOf(resp) != nil {
		t.Errorf("other browser's cookie: %d", resp.StatusCode)
	}
	forged := &http.Cookie{Name: flow.Name, Value: "forged"}
	if resp := e.finish(t, q2, forged, "forged"); resp.StatusCode != http.StatusBadRequest || sessionOf(resp) != nil {
		t.Errorf("forged state: %d", resp.StatusCode)
	}
}

// The ID token is refused unless nonce, iss, aud, exp and alg all check out.
func TestOIDCIDTokenVerification(t *testing.T) {
	cases := map[string]func(q url.Values, idp *fakeIssuer) func(c map[string]any) string{
		"nonce mismatch": func(url.Values, *fakeIssuer) func(map[string]any) string {
			return func(c map[string]any) string { c["nonce"] = "attacker"; return "RS256" }
		},
		"no nonce": func(url.Values, *fakeIssuer) func(map[string]any) string {
			return func(map[string]any) string { return "RS256" }
		},
		"wrong aud": func(q url.Values, _ *fakeIssuer) func(map[string]any) string {
			return func(c map[string]any) string { c["nonce"] = q.Get("nonce"); c["aud"] = "other-app"; return "RS256" }
		},
		"wrong iss": func(q url.Values, _ *fakeIssuer) func(map[string]any) string {
			return func(c map[string]any) string {
				c["nonce"] = q.Get("nonce")
				c["iss"] = "https://evil.example"
				return "RS256"
			}
		},
		"expired": func(q url.Values, idp *fakeIssuer) func(map[string]any) string {
			return func(c map[string]any) string {
				c["nonce"] = q.Get("nonce")
				c["exp"] = idp.now.Add(-time.Minute).Unix()
				return "RS256"
			}
		},
		"alg not allowed (ES256)": func(q url.Values, _ *fakeIssuer) func(map[string]any) string {
			return func(c map[string]any) string { c["nonce"] = q.Get("nonce"); return "ES256" }
		},
		"alg HS256": func(q url.Values, _ *fakeIssuer) func(map[string]any) string {
			return func(c map[string]any) string { c["nonce"] = q.Get("nonce"); return "HS256" }
		},
		"alg none": func(q url.Values, _ *fakeIssuer) func(map[string]any) string {
			return func(c map[string]any) string { c["nonce"] = q.Get("nonce"); return "none" }
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			e := newOIDCEnv(t)
			q, flow := e.begin(t)
			e.mint(mk(q, e.idp))
			resp := e.finish(t, q, flow, q.Get("state"))
			if resp.StatusCode != http.StatusUnauthorized || sessionOf(resp) != nil {
				t.Errorf("%d, want 401 and no session", resp.StatusCode)
			}
		})
	}
}

// A user whose groups map to no role signs in at the IdP but gets no
// session; a nested roles claim (Keycloak) maps.
func TestOIDCRoleMapping(t *testing.T) {
	e := newOIDCEnv(t)
	q, flow := e.begin(t)
	e.mint(func(c map[string]any) string {
		c["nonce"] = q.Get("nonce")
		c["groups"] = []string{"staff"}
		return "RS256"
	})
	if resp := e.finish(t, q, flow, q.Get("state")); resp.StatusCode != http.StatusForbidden || sessionOf(resp) != nil {
		t.Errorf("unmapped groups: %d", resp.StatusCode)
	}
	e = newOIDCEnv(t, func(c *auth.Config) { c.Roles.Claim = "realm_access.roles" })
	q, flow = e.begin(t)
	e.mint(func(c map[string]any) string {
		c["nonce"] = q.Get("nonce")
		c["realm_access"] = map[string]any{"roles": []string{"sw-admins"}}
		return "RS256"
	})
	resp := e.finish(t, q, flow, q.Get("state"))
	c := sessionOf(resp)
	if c == nil {
		t.Fatalf("nested claim: %d", resp.StatusCode)
	}
	var who struct{ Role string }
	_ = jsonDecode(do(t, "GET", e.srv.URL+"/api/v1/auth/whoami", withCookie(c, nil), "").Body, &who)
	if who.Role != "admin" {
		t.Errorf("nested claim role %q", who.Role)
	}
}

// Bearer JWTs from the issuer authenticate automation, audience-checked.
func TestOIDCBearerJWT(t *testing.T) {
	e := newOIDCEnv(t)
	idp := e.idp
	good := idp.claims("ci-bot", "swarmwatch-automation")
	good["groups"] = []string{"sw-viewers"}
	tok := idp.sign(t, "RS256", good)
	if got := do(t, "GET", e.srv.URL+"/api/v1/runs", bearerHdr(tok), "").StatusCode; got != 200 {
		t.Errorf("good jwt: %d", got)
	}
	if got := do(t, "POST", e.srv.URL+"/api/v1/colony/smoker", bearerHdr(tok), "{}").StatusCode; got != 403 {
		t.Errorf("viewer jwt write: %d, want 403", got)
	}
	bad := map[string]func(c map[string]any) string{
		"wrong aud": func(c map[string]any) string { c["aud"] = "grafana"; return "RS256" },
		"wrong iss": func(c map[string]any) string { c["iss"] = "https://evil.example"; return "RS256" },
		"expired":   func(c map[string]any) string { c["exp"] = idp.now.Add(-time.Minute).Unix(); return "RS256" },
		"ES256":     func(map[string]any) string { return "ES256" },
		"HS256":     func(map[string]any) string { return "HS256" },
		"none":      func(map[string]any) string { return "none" },
	}
	for name, f := range bad {
		c := idp.claims("ci-bot", "swarmwatch-automation")
		c["groups"] = []string{"sw-admins"}
		alg := f(c)
		if got := do(t, "GET", e.srv.URL+"/api/v1/runs", bearerHdr(idp.sign(t, alg, c)), "").StatusCode; got != 401 {
			t.Errorf("%s jwt: %d, want 401", name, got)
		}
	}
}

func TestOIDCConfigValidation(t *testing.T) {
	base := auth.OIDCConfig{Issuer: "https://id.example", ClientID: "c", ClientSecret: "s",
		RedirectURL: "https://sw.example/auth/callback"}
	roles := auth.RoleMapping{Viewer: []string{"g"}}
	for name, mut := range map[string]func(*auth.OIDCConfig){
		"http issuer":      func(c *auth.OIDCConfig) { c.Issuer = "http://id.example" },
		"no secret":        func(c *auth.OIDCConfig) { c.ClientSecret = "" },
		"http redirect":    func(c *auth.OIDCConfig) { c.RedirectURL = "http://sw.example/auth/callback" },
		"wrong callback":   func(c *auth.OIDCConfig) { c.RedirectURL = "https://sw.example/cb" },
		"alg none":         func(c *auth.OIDCConfig) { c.Algs = []string{"none"} },
		"alg HS256":        func(c *auth.OIDCConfig) { c.Algs = []string{"HS256"} },
		"missing issuer":   func(c *auth.OIDCConfig) { c.Issuer = "" },
		"missing client":   func(c *auth.OIDCConfig) { c.ClientID = "" },
		"missing redirect": func(c *auth.OIDCConfig) { c.RedirectURL = "" },
	} {
		c := base
		mut(&c)
		if _, err := auth.New(auth.Config{Mode: auth.ModeOIDC, ActorKey: []byte("k"), OIDC: c, Roles: roles}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := auth.New(auth.Config{Mode: auth.ModeOIDC, ActorKey: []byte("k"), OIDC: base}); err == nil {
		t.Error("no role mapping: accepted")
	}
	if _, err := auth.New(auth.Config{Mode: auth.ModeOIDC, ActorKey: []byte("k"), OIDC: base, Roles: roles}); err != nil {
		t.Errorf("valid config: %v", err)
	}
}

// An unauthenticated caller must not be able to make the server fetch the
// issuer's JWKS on every request by presenting JWTs with unknown key ids
// (or bad signatures): refreshes are rate limited, and a token signed with
// a real key still verifies.
func TestOIDCBearerForgedKeyDoesNotHammerJWKS(t *testing.T) {
	e := newOIDCEnv(t)
	idp := e.idp
	good := idp.claims("ci-bot", "swarmwatch-automation")
	good["groups"] = []string{"sw-viewers"}
	if got := do(t, "GET", e.srv.URL+"/api/v1/runs", bearerHdr(idp.sign(t, "RS256", good)), "").StatusCode; got != 200 {
		t.Fatalf("good jwt: %d", got)
	}
	before := idp.jwksHits.Load()
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 25 {
		s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256,
			Key: jose.JSONWebKey{Key: other, KeyID: "kid-" + strings.Repeat("x", i)}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(good)
		obj, _ := s.Sign(b)
		forged, _ := obj.CompactSerialize()
		// After 20 failures the client is rate limited (429) before its
		// token is even looked at.
		want := http.StatusUnauthorized
		if i >= 20 {
			want = http.StatusTooManyRequests
		}
		if got := do(t, "GET", e.srv.URL+"/api/v1/runs", bearerHdr(forged), "").StatusCode; got != want {
			t.Fatalf("forged jwt %d: %d, want %d", i, got, want)
		}
	}
	if n := idp.jwksHits.Load() - before; n > 1 {
		t.Errorf("25 forged JWTs caused %d JWKS fetches, want at most 1", n)
	}
}

// While the issuer is unreachable, bearer requests must not each trigger
// a discovery fetch (holding the provider lock for its whole timeout).
func TestOIDCDiscoveryFailureBacksOff(t *testing.T) {
	e := newOIDCEnv(t)
	e.idp.discoveryDown.Store(true)
	for range 10 {
		if got := do(t, "GET", e.srv.URL+"/api/v1/runs", bearerHdr("a.b.c"), "").StatusCode; got != 401 {
			t.Fatalf("bearer while the IdP is down: %d", got)
		}
	}
	if n := e.idp.discoveryHits.Load(); n > 1 {
		t.Errorf("10 bearer requests caused %d discovery fetches while the IdP was down, want at most 1", n)
	}
}
