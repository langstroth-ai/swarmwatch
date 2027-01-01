package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

func proxyServer(t *testing.T, cidrs string) *httptest.Server {
	t.Helper()
	ps, err := auth.ParseCIDRs(cidrs)
	if err != nil {
		t.Fatal(err)
	}
	// httptest serves on 127.0.0.1, whose Host is pinned like a loopback proxy's.
	a, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"), TrustedProxies: ps,
		Proxy: auth.ProxyConfig{Hosts: []string{"127.0.0.1"}},
		Roles: auth.RoleMapping{Admin: []string{"sw-admins"}, Viewer: []string{"staff"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Wrap(stub()))
	t.Cleanup(srv.Close)
	return srv
}

// Identity headers are trusted only from the configured proxy addresses.
// The test client connects from 127.0.0.1.
func TestProxyHeadersFromUntrustedPeerIgnored(t *testing.T) {
	admin := map[string]string{"X-Forwarded-User": "mallory", "X-Forwarded-Groups": "sw-admins",
		"X-Forwarded-For": "10.0.0.5"}
	untrusted := proxyServer(t, "10.0.0.0/8")
	for _, p := range []string{"/api/v1/runs", "/metrics", "/"} {
		if got := do(t, "GET", untrusted.URL+p, admin, "").StatusCode; got != http.StatusUnauthorized {
			t.Errorf("untrusted peer %s: %d, want 401", p, got)
		}
	}
	trusted := proxyServer(t, "127.0.0.1/32, ::1")
	if got := do(t, "PUT", trusted.URL+"/api/v1/cost-centers", admin, "{}").StatusCode; got != 200 {
		t.Errorf("trusted admin: %d", got)
	}
	viewer := map[string]string{"X-Forwarded-User": "vic", "X-Forwarded-Groups": "staff, other"}
	if got := do(t, "GET", trusted.URL+"/api/v1/runs", viewer, "").StatusCode; got != 200 {
		t.Errorf("trusted viewer read: %d", got)
	}
	if got := do(t, "POST", trusted.URL+"/api/v1/colony/smoker", viewer, "{}").StatusCode; got != 403 {
		t.Errorf("trusted viewer write: %d, want 403", got)
	}
	nobody := map[string]string{"X-Forwarded-User": "x", "X-Forwarded-Groups": "unmapped"}
	if got := do(t, "GET", trusted.URL+"/api/v1/runs", nobody, "").StatusCode; got != 403 {
		t.Errorf("unmapped groups: %d, want 403", got)
	}
	if got := do(t, "GET", trusted.URL+"/api/v1/runs", nil, "").StatusCode; got != 401 {
		t.Errorf("trusted peer without user: %d, want 401", got)
	}
}

func TestProxyModeNeedsCIDRs(t *testing.T) {
	if _, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"),
		Roles: auth.RoleMapping{Viewer: []string{"g"}}}); err == nil {
		t.Error("proxy mode without trusted CIDRs was accepted")
	}
}

// A proxy that appends its identity headers instead of replacing them
// leaves the client's own copy first. More than one user or groups header
// is ambiguous and must not authenticate, let alone pick the client's.
func TestProxyRepeatedIdentityHeadersRefused(t *testing.T) {
	srv := proxyServer(t, "127.0.0.1/32, ::1")
	send := func(users, groups []string) int {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/v1/cost-centers", nil)
		for _, u := range users {
			req.Header.Add("X-Forwarded-User", u)
		}
		for _, g := range groups {
			req.Header.Add("X-Forwarded-Groups", g)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// Client-supplied groups first, then the proxy's real ones.
	if got := send([]string{"vic"}, []string{"sw-admins", "staff"}); got != http.StatusUnauthorized {
		t.Errorf("two groups headers: %d, want 401", got)
	}
	// Client-supplied user first, then the proxy's.
	if got := send([]string{"carol-the-admin", "vic"}, []string{"sw-admins"}); got != http.StatusUnauthorized {
		t.Errorf("two user headers: %d, want 401", got)
	}
	if got := send([]string{"carol"}, []string{"sw-admins"}); got != http.StatusOK {
		t.Errorf("one of each: %d, want 200", got)
	}
}

// Trusting every address for identity headers is no proxy at all, and an
// IPv4-mapped IPv6 prefix must match the IPv4 peers it names.
func TestProxyCIDRValidation(t *testing.T) {
	for _, c := range []string{"0.0.0.0/0", "::/0", "10.0.0.0/8, ::/0"} {
		ps, err := auth.ParseCIDRs(c)
		if err != nil {
			continue
		}
		if _, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"), TrustedProxies: ps,
			Roles: auth.RoleMapping{Viewer: []string{"g"}}}); err == nil {
			t.Errorf("proxy CIDRs %q accepted", c)
		}
	}
	srv := proxyServer(t, "::ffff:127.0.0.0/104")
	if got := do(t, "GET", srv.URL+"/api/v1/runs", map[string]string{"X-Forwarded-User": "vic", "X-Forwarded-Groups": "staff"}, "").StatusCode; got != 200 {
		t.Errorf("v4-mapped prefix for an IPv4 peer: %d, want 200", got)
	}
}

// A loopback proxy (port-forward, sidecar, tailscale serve) shares its
// address with every local process and with DNS-rebinding web pages, so
// trusting loopback requires pinning the Host the proxy forwards.
func TestProxyLoopbackNeedsHosts(t *testing.T) {
	for _, c := range []string{"127.0.0.1/32", "::1", "127.0.0.0/8", "::ffff:127.0.0.0/104"} {
		ps, err := auth.ParseCIDRs(c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"), TrustedProxies: ps,
			Roles: auth.RoleMapping{Viewer: []string{"g"}}}); err == nil {
			t.Errorf("proxy CIDRs %q without -auth-proxy-hosts accepted", c)
		}
	}
	ps, _ := auth.ParseCIDRs("10.0.0.0/8")
	if _, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"), TrustedProxies: ps,
		Roles: auth.RoleMapping{Viewer: []string{"g"}}}); err != nil {
		t.Errorf("non-loopback proxy without hosts refused: %v", err)
	}
}

// Identity headers on any other Host (a rebinding page's own name, or a
// request that skipped the proxy) do not authenticate.
func TestProxyHostPinned(t *testing.T) {
	ps, _ := auth.ParseCIDRs("127.0.0.1/32, ::1")
	a, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"), TrustedProxies: ps,
		Proxy: auth.ProxyConfig{UserHeader: "Tailscale-User-Login", GroupsHeader: "Tailscale-User-Login",
			Hosts: []string{"Box.Example.ts.net:7417"}},
		Roles: auth.RoleMapping{Viewer: []string{"me@github"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Wrap(stub()))
	t.Cleanup(srv.Close)
	send := func(host, login string) int {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/runs", nil)
		req.Host = host
		if login != "" {
			req.Header.Set("Tailscale-User-Login", login)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := send("box.example.ts.net:7417", "me@github"); got != 200 {
		t.Errorf("pinned host, mapped login: %d, want 200", got)
	}
	if got := send("box.example.ts.net.:7417", "me@github"); got != 200 {
		t.Errorf("pinned host with trailing dot: %d, want 200", got)
	}
	for _, h := range []string{"evil.example.com:7417", "127.0.0.1:7417", "localhost:7417", "box.example.ts.net:7418", "box.example.ts.net"} {
		if got := send(h, "me@github"); got != http.StatusUnauthorized {
			t.Errorf("host %q: %d, want 401", h, got)
		}
	}
	if got := send("box.example.ts.net:7417", "someone@github"); got != http.StatusForbidden {
		t.Errorf("unmapped login: %d, want 403", got)
	}
}

// With -auth-tokens-dir, proxy mode also takes bearer tokens (automation),
// and a request with Authorization is judged by the token alone.
func TestProxyModeBearerTokens(t *testing.T) {
	dir := t.TempDir()
	writeTokens(t, dir, map[string]string{"ci": "viewer:" + strings.Repeat("c", 40)})
	ps, _ := auth.ParseCIDRs("127.0.0.1/32, ::1")
	a, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"), TrustedProxies: ps, TokensDir: dir,
		Proxy: auth.ProxyConfig{Hosts: []string{"127.0.0.1"}},
		Roles: auth.RoleMapping{Admin: []string{"sw-admins"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Wrap(stub()))
	t.Cleanup(srv.Close)
	tok := map[string]string{"Authorization": "Bearer " + strings.Repeat("c", 40)}
	if got := do(t, "GET", srv.URL+"/api/v1/runs", tok, "").StatusCode; got != 200 {
		t.Errorf("viewer token read: %d, want 200", got)
	}
	if got := do(t, "PUT", srv.URL+"/api/v1/cost-centers", tok, "{}").StatusCode; got != 403 {
		t.Errorf("viewer token write: %d, want 403", got)
	}
	// A wrong token with admin identity headers must not fall back to the headers.
	mixed := map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 40), "X-Forwarded-User": "a", "X-Forwarded-Groups": "sw-admins"}
	if got := do(t, "PUT", srv.URL+"/api/v1/cost-centers", mixed, "{}").StatusCode; got != 401 {
		t.Errorf("bad token plus identity headers: %d, want 401", got)
	}
	// Without a tokens dir, bearer tokens are refused in proxy mode.
	b, err := auth.New(auth.Config{Mode: auth.ModeProxy, ActorKey: []byte("k"), TrustedProxies: ps,
		Proxy: auth.ProxyConfig{Hosts: []string{"127.0.0.1"}}, Roles: auth.RoleMapping{Admin: []string{"sw-admins"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(b.Wrap(stub()))
	t.Cleanup(srv2.Close)
	if got := do(t, "GET", srv2.URL+"/api/v1/runs", tok, "").StatusCode; got != 401 {
		t.Errorf("token without tokens dir: %d, want 401", got)
	}
}
