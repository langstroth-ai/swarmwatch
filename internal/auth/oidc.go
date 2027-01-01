package auth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDCConfig configures oidc mode.
type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string // read from a file by the caller
	// RedirectURL is this server's callback, https://<host>/auth/callback.
	RedirectURL string
	// PostLogoutRedirectURL is where the IdP sends the browser after logout
	// (default: RedirectURL's origin + /).
	PostLogoutRedirectURL string
	Scopes                []string // default openid profile email groups
	// Audiences a bearer JWT may carry (any one); default ClientID.
	Audiences []string
	// Algs is the signing-algorithm allow-list (default RS256, ES256).
	Algs []string
}

// allowedAlgs are the asymmetric algorithms an operator may allow. "none"
// and the HMAC family are never accepted.
var allowedAlgs = map[string]bool{
	oidc.RS256: true, oidc.RS384: true, oidc.RS512: true,
	oidc.ES256: true, oidc.ES384: true, oidc.ES512: true,
	oidc.PS256: true, oidc.PS384: true, oidc.PS512: true, oidc.EdDSA: true,
}

const flowCookie = "__Host-swarmwatch-oidc"

// flowTTL bounds a login between redirect and callback.
const flowTTL = 10 * time.Minute

type pendingFlow struct {
	nonce, verifier, next string
	expires               time.Time
}

type oidcAuth struct {
	cfg    OIDCConfig
	roles  RoleMapping
	client *http.Client
	now    func() time.Time

	mu       sync.Mutex
	provider *oidc.Provider
	keys     *jwksCache
	endSess  string
	pending  map[string]pendingFlow
	// discErr and discAt remember a failed discovery, so that requests while
	// the issuer is unreachable do not each fetch it (under mu) again.
	discErr error
	discAt  time.Time
}

// discoveryRetryEvery is the least time between two discovery attempts
// after a failure.
const discoveryRetryEvery = 10 * time.Second

// secureURL accepts https, or http on a loopback host (local testing).
func secureURL(u *url.URL) bool {
	return u.Scheme == "https" || (u.Scheme == "http" && loopbackURL(u))
}

func loopbackURL(u *url.URL) bool {
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func newOIDC(cfg Config) (*oidcAuth, error) {
	c := cfg.OIDC
	if c.Issuer == "" || c.ClientID == "" || c.RedirectURL == "" {
		return nil, errors.New("auth mode oidc needs -auth-oidc-issuer, -auth-oidc-client-id and -auth-oidc-redirect-url")
	}
	if c.ClientSecret == "" {
		return nil, errors.New("auth mode oidc needs -auth-oidc-client-secret-file")
	}
	iu, err := url.Parse(c.Issuer)
	if err != nil || iu.Host == "" || !secureURL(iu) {
		return nil, fmt.Errorf("oidc issuer %q: want an https URL", c.Issuer)
	}
	ru, err := url.Parse(c.RedirectURL)
	if err != nil || ru.Host == "" || !secureURL(ru) {
		return nil, fmt.Errorf("oidc redirect URL %q: want an https URL", c.RedirectURL)
	}
	if ru.Path != "/auth/callback" {
		return nil, fmt.Errorf("oidc redirect URL %q: the path must be /auth/callback", c.RedirectURL)
	}
	if len(c.Scopes) == 0 {
		c.Scopes = []string{oidc.ScopeOpenID, "profile", "email", "groups"}
	}
	if !contains(c.Scopes, oidc.ScopeOpenID) {
		c.Scopes = append([]string{oidc.ScopeOpenID}, c.Scopes...)
	}
	if len(c.Audiences) == 0 {
		c.Audiences = []string{c.ClientID}
	}
	if len(c.Algs) == 0 {
		c.Algs = []string{oidc.RS256, oidc.ES256}
	}
	for _, alg := range c.Algs {
		if !allowedAlgs[alg] {
			return nil, fmt.Errorf("oidc signing algorithm %q is not allowed (asymmetric algorithms only)", alg)
		}
	}
	if c.PostLogoutRedirectURL == "" {
		c.PostLogoutRedirectURL = ru.Scheme + "://" + ru.Host + "/"
	}
	roles := cfg.Roles
	if roles.Claim == "" {
		roles.Claim = "groups"
	}
	if len(roles.Admin)+len(roles.Editor)+len(roles.Viewer) == 0 && roles.Default == RoleNone {
		return nil, errors.New("auth mode oidc needs a role mapping (-auth-admin-groups, -auth-editor-groups, -auth-viewer-groups or -auth-default-role)")
	}
	return &oidcAuth{cfg: c, roles: roles, client: cfg.HTTPClient, now: cfg.Now, pending: map[string]pendingFlow{}}, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (o *oidcAuth) ctx(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, o.client)
}

// getProvider discovers the issuer once; a failure is retried on the next
// request, so an IdP that is down at startup does not wedge the server.
func (o *oidcAuth) getProvider(ctx context.Context) (*oidc.Provider, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider != nil {
		return o.provider, nil
	}
	if o.discErr != nil && o.now().Sub(o.discAt) < discoveryRetryEvery {
		return nil, o.discErr
	}
	p, err := oidc.NewProvider(o.ctx(ctx), o.cfg.Issuer)
	var meta struct {
		EndSession string `json:"end_session_endpoint"`
		JWKS       string `json:"jwks_uri"`
	}
	if err == nil {
		err = p.Claims(&meta)
	}
	if err == nil && meta.JWKS == "" {
		err = errors.New("oidc: discovery has no jwks_uri")
	}
	if err != nil {
		o.discErr, o.discAt = err, o.now()
		return nil, err
	}
	o.provider, o.endSess, o.discErr = p, meta.EndSession, nil
	o.keys = &jwksCache{url: meta.JWKS, client: o.client, now: o.now}
	if o.keys.mayRefresh() {
		if err := o.keys.refresh(ctx); err != nil {
			o.keys.lastAttempt = time.Time{} // retry on the first token
		}
	}
	return p, nil
}

func (o *oidcAuth) oauth2(p *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{ClientID: o.cfg.ClientID, ClientSecret: o.cfg.ClientSecret, Endpoint: p.Endpoint(),
		RedirectURL: o.cfg.RedirectURL, Scopes: o.cfg.Scopes}
}

// verifier checks ID tokens and bearer JWTs against the issuer's keys,
// through the rate-limited jwksCache rather than go-oidc's RemoteKeySet.
func (o *oidcAuth) verifier(audienceChecked bool) *oidc.IDTokenVerifier {
	o.mu.Lock()
	keys := o.keys
	o.mu.Unlock()
	return oidc.NewVerifier(o.cfg.Issuer, keys, &oidc.Config{ClientID: o.cfg.ClientID, SkipClientIDCheck: audienceChecked,
		SupportedSigningAlgs: o.cfg.Algs, Now: o.now})
}

// start begins a login: state, nonce and a PKCE verifier are kept
// server-side; state is also bound to this browser by a cookie.
func (o *oidcAuth) start(w http.ResponseWriter, r *http.Request, a *Authenticator) {
	p, err := o.getProvider(r.Context())
	if err != nil {
		a.log.Warn("auth: oidc discovery", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "identity provider unavailable")
		return
	}
	state, nonce, verifier := randomString(32), randomString(32), oauth2.GenerateVerifier()
	now := o.now()
	o.mu.Lock()
	for k, f := range o.pending {
		if now.After(f.expires) {
			delete(o.pending, k)
		}
	}
	if len(o.pending) >= maxSessions { // drop the oldest flow rather than refuse every new login
		var oldest string
		var t time.Time
		for k, f := range o.pending {
			if t.IsZero() || f.expires.Before(t) {
				oldest, t = k, f.expires
			}
		}
		delete(o.pending, oldest)
	}
	o.pending[state] = pendingFlow{nonce: nonce, verifier: verifier,
		next: SafeNext(r.URL.Query().Get("next")), expires: now.Add(flowTTL)}
	o.mu.Unlock()
	// Lax, not Strict: the callback is a top-level navigation from the IdP.
	http.SetCookie(w, &http.Cookie{Name: flowCookie, Value: state, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(flowTTL / time.Second)})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, o.oauth2(p).AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)),
		http.StatusFound)
}

// callback finishes a login. The flow is single-use: a replayed or forged
// state finds nothing.
func (o *oidcAuth) callback(w http.ResponseWriter, r *http.Request, a *Authenticator) {
	fail := func(code int, why string) {
		a.log.Info("auth: oidc login refused", "reason", why)
		a.audit(r, nil, code, "login-failed")
		clearCookie(w, flowCookie, http.SameSiteLaxMode)
		writeErr(w, code, "login failed: "+why)
	}
	q := r.URL.Query()
	state := q.Get("state")
	c, err := r.Cookie(flowCookie)
	if state == "" || err != nil || len(c.Value) != len(state) || c.Value != state {
		fail(http.StatusBadRequest, "state does not match this browser")
		return
	}
	o.mu.Lock()
	f, ok := o.pending[state]
	delete(o.pending, state)
	o.mu.Unlock()
	if !ok || o.now().After(f.expires) {
		fail(http.StatusBadRequest, "unknown or expired state")
		return
	}
	if e := q.Get("error"); e != "" {
		fail(http.StatusUnauthorized, "identity provider: "+truncate(e, 64))
		return
	}
	p, err := o.getProvider(r.Context())
	if err != nil {
		fail(http.StatusServiceUnavailable, "identity provider unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(o.ctx(r.Context()), 15*time.Second)
	defer cancel()
	tok, err := o.oauth2(p).Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.verifier))
	if err != nil {
		a.log.Info("auth: oidc code exchange", "err", err)
		fail(http.StatusUnauthorized, "code exchange failed")
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		fail(http.StatusUnauthorized, "no id_token")
		return
	}
	idt, err := o.verifier(false).Verify(ctx, raw)
	if err != nil {
		a.log.Info("auth: oidc id token", "err", err)
		fail(http.StatusUnauthorized, "id token rejected")
		return
	}
	if len(idt.Nonce) != len(f.nonce) || idt.Nonce != f.nonce {
		fail(http.StatusUnauthorized, "nonce mismatch")
		return
	}
	role, err := o.role(idt)
	if err != nil {
		fail(http.StatusUnauthorized, "unreadable claims")
		return
	}
	actor := a.actor("oidc", idt.Issuer+"\x00"+idt.Subject)
	if role == RoleNone {
		a.audit(r, &Principal{Actor: actor, Method: "oidc"}, http.StatusForbidden, "login-denied")
		clearCookie(w, flowCookie, http.SameSiteLaxMode)
		writeErr(w, http.StatusForbidden, "signed in, but no swarmwatch role is mapped to your groups")
		return
	}
	s := &session{actor: actor, role: role, method: "oidc", idToken: raw}
	id := a.sessions.create(s)
	clearCookie(w, flowCookie, http.SameSiteLaxMode)
	a.setSessionCookie(w, r, id)
	a.audit(r, &Principal{Actor: actor, Role: role, Method: "oidc"}, http.StatusOK, "login")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = continuePage.Execute(w, struct{ Next string }{f.next})
}

// bearer verifies a bearer JWT from the issuer for automation: signature,
// iss, exp, alg allow-list and one of the configured audiences.
func (o *oidcAuth) bearer(ctx context.Context, a *Authenticator, raw string) *Principal {
	if strings.Count(raw, ".") != 2 {
		return nil
	}
	if _, err := o.getProvider(ctx); err != nil {
		a.log.Warn("auth: oidc discovery", "err", err)
		return nil
	}
	idt, err := o.verifier(true).Verify(o.ctx(ctx), raw)
	if err != nil {
		return nil
	}
	ok := false
	for _, aud := range idt.Audience {
		ok = ok || contains(o.cfg.Audiences, aud)
	}
	if !ok {
		return nil
	}
	role, err := o.role(idt)
	if err != nil || role == RoleNone {
		return &Principal{Actor: a.actor("oidc", idt.Issuer+"\x00"+idt.Subject), Role: RoleNone, Method: "oidc-bearer"}
	}
	return &Principal{Actor: a.actor("oidc", idt.Issuer+"\x00"+idt.Subject), Role: role, Method: "oidc-bearer"}
}

func (o *oidcAuth) role(idt *oidc.IDToken) (Role, error) {
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return RoleNone, err
	}
	return o.roles.Map(claimStrings(claims, o.roles.Claim)), nil
}

// claimStrings reads a (dotted-path) claim as a list of strings: an array
// of strings, or one string split on commas and spaces.
func claimStrings(claims map[string]any, path string) []string {
	var v any = claims
	for _, part := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[part]
	}
	switch t := v.(type) {
	case string:
		return strings.FieldsFunc(t, func(r rune) bool { return r == ',' || r == ' ' })
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func (o *oidcAuth) endSessionURL(ctx context.Context, idToken string) string {
	if _, err := o.getProvider(ctx); err != nil {
		return ""
	}
	o.mu.Lock()
	end := o.endSess
	o.mu.Unlock()
	u, err := url.Parse(end)
	if end == "" || err != nil || !secureURL(u) {
		return ""
	}
	q := u.Query()
	q.Set("client_id", o.cfg.ClientID)
	q.Set("post_logout_redirect_uri", o.cfg.PostLogoutRedirectURL)
	if idToken != "" {
		q.Set("id_token_hint", idToken)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
