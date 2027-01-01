package auth_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

// loginAt posts the token form as a request from remote to host, with
// extra headers and optionally over TLS, and returns the recorder.
func loginAt(t *testing.T, h http.Handler, remote, host string, tlsOn bool, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/auth/login",
		strings.NewReader(url.Values{"token": {editorTok}, "next": {"/cost"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr, req.Host = remote, host
	if tlsOn {
		req.TLS = &tls.ConnectionState{}
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getWith(h http.Handler, remote, host string, tlsOn bool, c *http.Cookie, hdr map[string]string) int {
	req := httptest.NewRequest(http.MethodGet, "http://"+host+"/api/v1/runs", nil)
	req.RemoteAddr, req.Host = remote, host
	if tlsOn {
		req.TLS = &tls.ConnectionState{}
	}
	req.AddCookie(c)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func onlyCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	cs := rec.Result().Cookies()
	if len(cs) != 1 {
		t.Fatalf("login set %d cookies, want 1", len(cs))
	}
	return cs[0]
}

// The session cookie is Secure (and __Host- scoped) whenever the browser
// is on a secure origin: TLS, a proxy reporting https, or http://localhost.
// Over plain http to a LAN address a Secure cookie would be dropped by the
// browser and token login would loop, so there it is a plain cookie.
func TestSessionCookieSecureFollowsTheOrigin(t *testing.T) {
	env := newTokenEnv(t)
	h := env.a.Wrap(stub())
	const lan, lanHost = "192.168.1.20:51000", "swarmwatch.lan:8080"

	for _, c := range []struct {
		name         string
		remote, host string
		tls          bool
		hdr          map[string]string
		secure       bool
	}{
		{"TLS", lan, lanHost, true, nil, true},
		{"proxy says https", "10.0.0.5:40000", lanHost, false, map[string]string{"X-Forwarded-Proto": "https"}, true},
		{"proxy chain says https", "10.0.0.5:40000", lanHost, false, map[string]string{"X-Forwarded-Proto": "https, http"}, true},
		{"localhost", "127.0.0.1:40000", "localhost:8080", false, nil, true},
		{"loopback IPv6", "[::1]:40000", "[::1]:8080", false, nil, true},
		{"plain http on the LAN", lan, lanHost, false, nil, false},
		{"proxy says http", "10.0.0.5:40000", lanHost, false, map[string]string{"X-Forwarded-Proto": "http"}, false},
		{"loopback peer, LAN host (local proxy)", "127.0.0.1:40000", lanHost, false, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ck := onlyCookie(t, loginAt(t, h, c.remote, c.host, c.tls, c.hdr))
			if ck.Secure != c.secure {
				t.Errorf("Secure = %v, want %v", ck.Secure, c.secure)
			}
			wantName := auth.PlainSessionCookie
			if c.secure {
				wantName = auth.SessionCookie
			}
			if ck.Name != wantName || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" {
				t.Errorf("cookie %+v, want %s HttpOnly SameSite=Strict Path=/", ck, wantName)
			}
			// The browser sends it back and the session works.
			if got := getWith(h, c.remote, c.host, c.tls, ck, c.hdr); got != http.StatusOK {
				t.Errorf("session read: %d", got)
			}
		})
	}

	// On a secure origin only the __Host- cookie counts: a plain cookie
	// (which http or a sibling host could plant) does not log anyone in.
	ck := onlyCookie(t, loginAt(t, h, lan, lanHost, false, nil))
	if got := getWith(h, lan, lanHost, true, ck, nil); got != http.StatusUnauthorized {
		t.Errorf("plain cookie on TLS: %d, want 401", got)
	}
}
