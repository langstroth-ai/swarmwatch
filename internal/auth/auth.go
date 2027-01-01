// Package auth authenticates and authorizes requests to the API, the UI and
// /metrics (ADR 0007). One Authenticator runs in one of four modes:
//
//	none   no identity; reads open, writes keep the -api-token rule (single user)
//	token  static bearer tokens from files, each with a role; browser sessions
//	oidc   authorization code + PKCE login; bearer JWTs from the same issuer
//	proxy  identity headers, only from trusted proxy addresses
//
// Every request outside /auth/*, /api/v1/healthz and /api/v1/readyz needs
// a principal whose role covers Required(method, path).
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Mode selects how principals are identified.
type Mode string

// The auth modes.
const (
	ModeNone  Mode = "none"
	ModeToken Mode = "token"
	ModeOIDC  Mode = "oidc"
	ModeProxy Mode = "proxy"
)

// ParseMode parses an auth mode; the empty string is none.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(strings.ToLower(strings.TrimSpace(s))); m {
	case "":
		return ModeNone, nil
	case ModeNone, ModeToken, ModeOIDC, ModeProxy:
		return m, nil
	}
	return "", fmt.Errorf("unknown auth mode %q (want none, token, oidc or proxy)", s)
}

// CheckListener refuses mode none on a non-loopback listener unless the
// operator explicitly allows unauthenticated access (the chart does so only
// for a ClusterIP Service).
func CheckListener(mode Mode, loopback, allowUnauthenticated bool) error {
	if mode == ModeNone && !loopback && !allowUnauthenticated {
		return errors.New("auth mode none on a non-loopback listener exposes every run, agent and cost to the network: " +
			"set -auth-mode token|oidc|proxy, listen on loopback, or pass -auth-allow-unauthenticated " +
			"when the port is only reachable through a port-forward or a ClusterIP Service")
	}
	return nil
}

// Config configures an Authenticator.
type Config struct {
	Mode Mode
	// ActorKey keys the pseudonymous actor ids in audit records.
	ActorKey []byte
	// MetricsToken, when set, is a bearer token that grants GET /metrics
	// and nothing else.
	MetricsToken string

	// TokensDir (token mode) holds one "<role>:<token>" file per principal.
	TokensDir string
	// ReloadInterval is how often TokensDir is re-read (default 10s).
	ReloadInterval time.Duration

	// SessionTTL and SessionIdle bound browser sessions (default 8h, 1h).
	SessionTTL, SessionIdle time.Duration

	OIDC  OIDCConfig
	Proxy ProxyConfig
	Roles RoleMapping
	// TrustedProxies are the addresses whose X-Forwarded-For is believed
	// when charging login attempts to a client. Proxy mode trusts identity
	// headers only from these.
	TrustedProxies []netip.Prefix

	Log *slog.Logger
	Now func() time.Time
	// HTTPClient is used for OIDC discovery, JWKS and token requests.
	HTTPClient *http.Client
}

// ProxyConfig configures proxy mode.
type ProxyConfig struct {
	UserHeader   string // default X-Forwarded-User
	GroupsHeader string // default X-Forwarded-Groups
	// Hosts, when set, are the only Host values (host or host:port,
	// case-insensitive) on which identity headers are believed. A proxy on
	// loopback (a port-forward, a sidecar, tailscale serve) shares that
	// address with every local process and with web pages that rebind a
	// DNS name to 127.0.0.1; a browser cannot forge Host, so pinning it to
	// the proxy's public name keeps rebinding pages out.
	Hosts []string
}

// Principal is an authenticated caller.
type Principal struct {
	Actor  string // pseudonymous: act_ + 16 hex
	Role   Role
	Method string // token, session, oidc, oidc-bearer, proxy, metrics
	sess   *session
	sessID string
}

type ctxKey struct{}

// FromContext returns the request's principal, or nil.
func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}

// Authenticator enforces the configured mode.
type Authenticator struct {
	cfg      Config
	log      *slog.Logger
	now      func() time.Time
	tokens   *tokenStore
	sessions *sessionStore
	limit    *limiter
	badAuth  *FailureLimiter // wrong bearer tokens, per client
	oidc     *oidcAuth
	metrics  [sha256.Size]byte
	hasMet   bool
}

// New validates cfg and returns an Authenticator. In token mode it loads
// the tokens once (an empty or unreadable directory is an error).
func New(cfg Config) (*Authenticator, error) {
	if cfg.Mode == "" {
		cfg.Mode = ModeNone
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ReloadInterval <= 0 {
		cfg.ReloadInterval = 10 * time.Second
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 8 * time.Hour
	}
	if cfg.SessionIdle <= 0 {
		cfg.SessionIdle = time.Hour
	}
	if cfg.Proxy.UserHeader == "" {
		cfg.Proxy.UserHeader = "X-Forwarded-User"
	}
	if cfg.Proxy.GroupsHeader == "" {
		cfg.Proxy.GroupsHeader = "X-Forwarded-Groups"
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	if len(cfg.ActorKey) == 0 && cfg.Mode != ModeNone {
		return nil, errors.New("auth: ActorKey is required")
	}
	a := &Authenticator{cfg: cfg, log: cfg.Log, now: cfg.Now,
		sessions: newSessionStore(cfg.SessionTTL, cfg.SessionIdle, cfg.Now), limit: newLimiter(cfg.Now), badAuth: newFailureLimiter(cfg.Now)}
	if cfg.MetricsToken != "" {
		if len(cfg.MetricsToken) < MinTokenLen {
			return nil, fmt.Errorf("metrics token shorter than %d characters", MinTokenLen)
		}
		a.metrics, a.hasMet = sha256.Sum256([]byte(cfg.MetricsToken)), true
	}
	for _, p := range cfg.TrustedProxies {
		if p.Bits() == 0 {
			return nil, fmt.Errorf("-auth-proxy-cidrs %s trusts every address (identity headers, X-Forwarded-For); list the proxies' addresses", p)
		}
	}
	switch cfg.Mode {
	case ModeNone:
	case ModeToken:
		if cfg.TokensDir == "" {
			return nil, errors.New("auth mode token needs -auth-tokens-dir")
		}
		a.tokens = &tokenStore{dir: cfg.TokensDir}
		n, errs, err := a.tokens.load()
		for _, e := range errs {
			a.log.Warn("auth: skipped API token file", "err", e)
		}
		if err != nil {
			return nil, err
		}
		a.log.Info("auth: API tokens loaded", "count", n)
	case ModeOIDC:
		o, err := newOIDC(cfg)
		if err != nil {
			return nil, err
		}
		a.oidc = o
	case ModeProxy:
		if len(cfg.TrustedProxies) == 0 {
			return nil, errors.New("auth mode proxy needs -auth-proxy-cidrs: identity headers are only trusted from those addresses")
		}
		if len(cfg.Proxy.Hosts) == 0 && trustsLoopback(cfg.TrustedProxies) {
			return nil, errors.New("auth mode proxy trusting a loopback address needs -auth-proxy-hosts: every local process and any web page that rebinds a DNS name to 127.0.0.1 reaches loopback, so identity headers are believed only on the proxy's own host name")
		}
		if cfg.TokensDir != "" {
			// Bearer tokens for automation next to the proxy's browsers.
			a.tokens = &tokenStore{dir: cfg.TokensDir}
			n, errs, err := a.tokens.load()
			for _, e := range errs {
				a.log.Warn("auth: skipped API token file", "err", e)
			}
			if err != nil {
				return nil, err
			}
			a.log.Info("auth: API tokens loaded (proxy mode bearer tokens)", "count", n)
		}

		if len(cfg.Roles.Admin)+len(cfg.Roles.Editor)+len(cfg.Roles.Viewer) == 0 && cfg.Roles.Default == RoleNone {
			return nil, errors.New("auth mode proxy needs a role mapping (-auth-admin-groups, -auth-editor-groups, -auth-viewer-groups or -auth-default-role)")
		}
	default:
		return nil, fmt.Errorf("unknown auth mode %q", cfg.Mode)
	}
	return a, nil
}

// Mode returns the configured mode.
func (a *Authenticator) Mode() Mode { return a.cfg.Mode }

// ReloadTokens re-reads the token directory (token mode). A token that is
// gone stops working at once, and so do the sessions created from it.
func (a *Authenticator) ReloadTokens() error {
	if a.tokens == nil {
		return nil
	}
	_, errs, err := a.tokens.load()
	for _, e := range errs {
		a.log.Warn("auth: skipped API token file", "err", e)
	}
	return err
}

// Run reloads the token directory every ReloadInterval until ctx ends.
func (a *Authenticator) Run(ctx context.Context) {
	if a.tokens == nil {
		return
	}
	t := time.NewTicker(a.cfg.ReloadInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := a.ReloadTokens(); err != nil {
				a.log.Warn("auth: reload API tokens", "err", err)
			}
		}
	}
}

// actor returns the pseudonymous actor id for a raw subject.
func (a *Authenticator) actor(method, subject string) string {
	m := hmac.New(sha256.New, a.cfg.ActorKey)
	m.Write([]byte(method))
	m.Write([]byte{0})
	m.Write([]byte(subject))
	return "act_" + hex.EncodeToString(m.Sum(nil))[:16]
}

// bearer returns the Authorization bearer credential and whether the header
// was present at all.
func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	scheme, cred, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", true
	}
	return strings.TrimSpace(cred), true
}

// authenticate identifies the caller, or returns nil. A request carrying an
// Authorization header is judged by it alone, never by a cookie.
func (a *Authenticator) authenticate(r *http.Request) *Principal {
	switch a.cfg.Mode {
	case ModeProxy:
		// With -auth-tokens-dir, a request carrying Authorization is judged
		// by its bearer token alone, never by identity headers.
		if tok, present := bearer(r); present {
			if tok == "" || a.tokens == nil {
				return nil
			}
			if e, ok := a.tokens.lookup(tok); ok {
				return &Principal{Actor: a.actor("token", e.name), Role: e.role, Method: "token"}
			}
			return nil
		}
		return a.proxyPrincipal(r)
	case ModeNone:
		return nil
	}
	if tok, present := bearer(r); present {
		if tok == "" {
			return nil
		}
		switch a.cfg.Mode {
		case ModeToken:
			if e, ok := a.tokens.lookup(tok); ok {
				return &Principal{Actor: a.actor("token", e.name), Role: e.role, Method: "token"}
			}
		case ModeOIDC:
			return a.oidc.bearer(r.Context(), a, tok)
		}
		return nil
	}
	c, err := sessionCookie(r)
	if err != nil {
		return nil
	}
	s := a.sessions.get(c.Value)
	if s == nil {
		return nil
	}
	role := s.role
	if s.method == "token" {
		e, ok := a.tokens.byDigest(s.tokenDigest)
		if !ok { // revoked since login
			a.sessions.delete(c.Value)
			return nil
		}
		role = e.role // a demotion applies at once
	}
	return &Principal{Actor: s.actor, Role: role, Method: "session", sess: s, sessID: c.Value}
}

func (a *Authenticator) proxyPrincipal(r *http.Request) *Principal {
	if !inPrefixes(peerAddr(r), a.cfg.TrustedProxies) {
		return nil // headers from anyone else are ignored
	}
	if len(a.cfg.Proxy.Hosts) > 0 && !hostAllowed(r.Host, a.cfg.Proxy.Hosts) {
		return nil // not addressed to the proxy's name: a rebinding page or a bypass
	}
	// A proxy that appends rather than replaces would leave a client's own
	// header first; more than one copy is ambiguous, so it is refused.
	users, groupVals := r.Header.Values(a.cfg.Proxy.UserHeader), r.Header.Values(a.cfg.Proxy.GroupsHeader)
	if len(users) != 1 || len(groupVals) > 1 {
		if len(users) > 1 || len(groupVals) > 1 {
			a.log.Warn("auth: proxy request with repeated identity headers refused", "peer", peerAddr(r).String())
		}
		return nil
	}
	user := strings.TrimSpace(users[0])
	if user == "" {
		return nil
	}
	var groups []string
	for _, v := range groupVals {
		groups = append(groups, SplitList(v)...)
	}
	role := a.cfg.Roles.Map(groups)
	return &Principal{Actor: a.actor("proxy", user), Role: role, Method: "proxy"}
}

func (a *Authenticator) metricsBearer(r *http.Request) bool {
	if !a.hasMet {
		return false
	}
	tok, _ := bearer(r)
	d := sha256.Sum256([]byte(tok))
	return tok != "" && subtle.ConstantTimeCompare(d[:], a.metrics[:]) == 1
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// Wrap enforces authentication and roles in front of next, and serves
// /auth/* and /api/v1/auth/whoami itself.
func (a *Authenticator) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/login":
			a.login(w, r)
			return
		case "/auth/callback":
			a.callback(w, r)
			return
		case "/auth/logout":
			a.logout(w, r)
			return
		}
		_, hasBearer := bearer(r)
		client := clientAddr(r, a.cfg.TrustedProxies)
		if blocked, wait := a.badAuth.Blocked(client); hasBearer && blocked {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
			a.audit(r, nil, http.StatusTooManyRequests, "bearer-rate-limited")
			writeErr(w, http.StatusTooManyRequests, "too many failed credentials; retry later")
			return
		}
		p := a.authenticate(r)
		if p != nil {
			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, p))
		} else if hasBearer && a.cfg.Mode != ModeNone && (r.URL.Path != "/metrics" || !a.metricsBearer(r)) {
			a.badAuth.Fail(client)
		}
		path := r.URL.Path
		switch {
		case path == "/api/v1/auth/whoami":
			a.whoami(w, r, p)
			return
		case path == "/api/v1/healthz" || path == "/api/v1/readyz":
			next.ServeHTTP(w, r)
			return
		case path == "/metrics" && a.metricsBearer(r):
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{},
				&Principal{Actor: "metrics", Role: RoleNone, Method: "metrics"})))
			return
		case path == "/metrics" && a.hasMet && a.cfg.Mode == ModeNone:
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if a.cfg.Mode == ModeNone {
			a.serveAudited(w, r, next, &Principal{Actor: "anonymous", Method: "none"})
			return
		}
		if p == nil {
			a.unauthenticated(w, r)
			return
		}
		if need := Required(r.Method, path); p.Role < need {
			a.audit(r, p, http.StatusForbidden, "denied")
			writeErr(w, http.StatusForbidden, "forbidden: needs role "+need.String())
			return
		}
		if p.sess != nil && !safeMethod(r.Method) && !a.csrfOK(r, p.sess, false) {
			a.audit(r, p, http.StatusForbidden, "csrf")
			writeErr(w, http.StatusForbidden, "missing or wrong X-CSRF-Token")
			return
		}
		a.serveAudited(w, r, next, p)
	})
}

// csrfOK checks the session's CSRF token in X-CSRF-Token or, for the
// sign-out form only, a csrf form field (parsing a form elsewhere would
// consume an API request's body).
func (a *Authenticator) csrfOK(r *http.Request, s *session, form bool) bool {
	got := r.Header.Get("X-CSRF-Token")
	if got == "" && form && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		got = r.PostFormValue("csrf")
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.csrf)) == 1
}

// unauthenticated answers a request without a principal: browsers asking
// for a UI page go to the login page, everything else gets 401.
func (a *Authenticator) unauthenticated(w http.ResponseWriter, r *http.Request) {
	if (a.cfg.Mode == ModeToken || a.cfg.Mode == ModeOIDC) && r.Method == http.MethodGet && r.Header.Get("Authorization") == "" &&
		!strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/metrics" {
		http.Redirect(w, r, "/auth/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeErr(w, http.StatusUnauthorized, "unauthorized")
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (s *statusWriter) WriteHeader(c int) {
	if s.code == 0 {
		s.code = c
	}
	s.ResponseWriter.WriteHeader(c)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// serveAudited serves the request and audits it when it changes state.
func (a *Authenticator) serveAudited(w http.ResponseWriter, r *http.Request, next http.Handler, p *Principal) {
	if safeMethod(r.Method) {
		next.ServeHTTP(w, r)
		return
	}
	sw := &statusWriter{ResponseWriter: w}
	next.ServeHTTP(sw, r)
	if sw.code == 0 {
		sw.code = http.StatusOK
	}
	a.audit(r, p, sw.code, "write")
}

// audit logs one audit record. Bodies are never logged.
func (a *Authenticator) audit(r *http.Request, p *Principal, status int, event string) {
	actor, role, method := "anonymous", RoleNone, "none"
	if p != nil {
		actor, role, method = p.Actor, p.Role, p.Method
	}
	a.log.Info("audit", "event", event, "actor", actor, "role", role.String(), "auth", method,
		"http_method", r.Method, "path", r.URL.Path, "status", status)
}

func (a *Authenticator) whoami(w http.ResponseWriter, r *http.Request, p *Principal) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.cfg.Mode == ModeNone {
		writeJSON(w, http.StatusOK, map[string]any{"mode": ModeNone, "authenticated": false})
		return
	}
	if p == nil || p.Method == "metrics" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	out := map[string]any{"mode": a.cfg.Mode, "authenticated": true, "actor": p.Actor, "role": p.Role.String(),
		"auth": p.Method}
	if p.sess != nil {
		out["csrf"] = p.sess.csrf
		out["logout"] = true
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// rateLimited charges one login attempt to the client and answers 429 when
// over the limit.
func (a *Authenticator) rateLimited(w http.ResponseWriter, r *http.Request) bool {
	ok, wait := a.limit.take(limitKey(clientAddr(r, a.cfg.TrustedProxies)))
	if ok {
		return false
	}
	secs := int(wait/time.Second) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	a.audit(r, nil, http.StatusTooManyRequests, "login-rate-limited")
	writeErr(w, http.StatusTooManyRequests, "too many login attempts; retry later")
	return true
}

// setSessionCookie sets the session cookie: Secure and __Host- scoped on a
// secure origin (see secureRequest), plain over http so a token login on a
// LAN address without TLS still works.
func (a *Authenticator) setSessionCookie(w http.ResponseWriter, r *http.Request, id string) {
	name, secure := PlainSessionCookie, false
	if secureRequest(r) {
		name, secure = SessionCookie, true
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: id, Path: "/", HttpOnly: true, Secure: secure,
		SameSite: http.SameSiteStrictMode, MaxAge: int(a.cfg.SessionTTL / time.Second)})
}

// clearSessionCookies expires both session cookie names.
func clearSessionCookies(w http.ResponseWriter) {
	clearCookie(w, SessionCookie, http.SameSiteStrictMode)
	http.SetCookie(w, &http.Cookie{Name: PlainSessionCookie, Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

func clearCookie(w http.ResponseWriter, name string, same http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: same, MaxAge: -1})
}

// SafeNext returns next when it is a local path, else "/". It refuses
// scheme-relative (//host) and backslash (/\host) forms browsers treat as
// another origin.
func SafeNext(next string) string {
	if next == "" || next[0] != '/' || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") ||
		strings.ContainsAny(next, "\\\r\n\t") || strings.HasPrefix(next, "/auth/") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return next
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// trustsLoopback reports whether any trusted proxy prefix covers a
// loopback address.
func trustsLoopback(ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(netip.MustParseAddr("127.0.0.1")) || p.Contains(netip.MustParseAddr("::ffff:127.0.0.1")) || p.Contains(netip.IPv6Loopback()) || p.Addr().IsLoopback() {
			return true
		}
	}
	return false
}

// HostAllowed reports whether a request's Host matches the allowed list: an
// entry with a port must match host:port, one without matches the host on
// any port.
func HostAllowed(hostport string, allowed []string) bool { return hostAllowed(hostport, allowed) }

// PinnedHosts are the proxy's own host names (-auth-proxy-hosts) in proxy
// mode, nil otherwise. A loopback listener also answers on these names: the
// proxy (a port-forward, sidecar or tailscale serve) forwards them unchanged.
func (a *Authenticator) PinnedHosts() []string {
	if a == nil || a.cfg.Mode != ModeProxy {
		return nil
	}
	return a.cfg.Proxy.Hosts
}

// hostAllowed matches a request's Host against the allowed list: an entry
// with a port must match host:port, one without matches the host on any
// port.
func hostAllowed(hostport string, allowed []string) bool {
	host, port := splitHost(hostport)
	for _, a := range allowed {
		ah, ap := splitHost(a)
		if ah != "" && ah == host && (ap == "" || ap == port) {
			return true
		}
	}
	return false
}

// splitHost lowercases a host or host:port and drops a trailing dot.
func splitHost(hostport string) (host, port string) {
	host = strings.ToLower(strings.TrimSpace(hostport))
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port = h, p
	}
	return strings.TrimSuffix(host, "."), port
}
