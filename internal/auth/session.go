package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// SessionCookie is the session cookie's name on a secure connection. The
// __Host- prefix makes the browser insist on Secure, Path=/ and no Domain.
const SessionCookie = "__Host-swarmwatch-session"

// PlainSessionCookie is the session cookie's name over plain HTTP (a LAN
// address without TLS), where the cookie cannot be Secure and so cannot
// carry the __Host- prefix.
const PlainSessionCookie = "swarmwatch-session"

// secureRequest reports whether the browser reached us over a secure
// origin, so the session cookie can be Secure: TLS on this listener, a
// proxy saying X-Forwarded-Proto: https, or http://localhost directly
// (browsers treat loopback as secure and accept Secure cookies there).
//
// X-Forwarded-Proto is believed from any peer because it can only turn
// Secure on: a client that lies gets a cookie its own browser will not
// send back over http, and cannot make anyone else's cookie insecure.
func secureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if p, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ","); strings.EqualFold(strings.TrimSpace(p), "https") {
		return true
	}
	return peerAddr(r).IsLoopback() && loopbackHost(r.Host)
}

// loopbackHost reports whether a Host header names this machine's loopback.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// sessionCookie returns the request's session cookie. On a secure request
// only the __Host- cookie counts, so a plain cookie planted over http (or
// by a sibling host) cannot fixate a session on the TLS origin.
func sessionCookie(r *http.Request) (*http.Cookie, error) {
	c, err := r.Cookie(SessionCookie)
	if err == nil || secureRequest(r) {
		return c, err
	}
	return r.Cookie(PlainSessionCookie)
}

// maxSessions bounds memory; the oldest session is evicted first.
const maxSessions = 10_000

// session is a server-side browser session. The cookie holds only a random
// id; the store keys sessions by the id's digest.
type session struct {
	actor    string
	role     Role
	method   string // token, oidc
	csrf     string
	created  time.Time
	lastSeen time.Time
	expires  time.Time
	// token mode: the digest of the token the session came from, re-checked
	// on every request so revoking the token ends the session.
	tokenDigest [sha256.Size]byte
	// oidc: the ID token, for id_token_hint at logout.
	idToken string
}

type sessionStore struct {
	ttl, idle time.Duration
	now       func() time.Time

	mu sync.Mutex
	m  map[[sha256.Size]byte]*session
}

func newSessionStore(ttl, idle time.Duration, now func() time.Time) *sessionStore {
	return &sessionStore{ttl: ttl, idle: idle, now: now, m: map[[sha256.Size]byte]*session{}}
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func sessionKey(id string) [sha256.Size]byte { return sha256.Sum256([]byte(id)) }

// create stores s and returns its cookie id.
func (st *sessionStore) create(s *session) string {
	now := st.now()
	s.created, s.lastSeen, s.expires = now, now, now.Add(st.ttl)
	s.csrf = randomString(32)
	id := randomString(32)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked(now)
	if len(st.m) >= maxSessions {
		var oldest [sha256.Size]byte
		var t time.Time
		for k, v := range st.m {
			if t.IsZero() || v.created.Before(t) {
				oldest, t = k, v.created
			}
		}
		delete(st.m, oldest)
	}
	st.m[sessionKey(id)] = s
	return id
}

// get returns the live session for id, refreshing its idle timer.
func (st *sessionStore) get(id string) *session {
	if id == "" {
		return nil
	}
	k := sessionKey(id)
	now := st.now()
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.m[k]
	if s == nil {
		return nil
	}
	if !now.Before(s.expires) || (st.idle > 0 && now.Sub(s.lastSeen) >= st.idle) {
		delete(st.m, k)
		return nil
	}
	s.lastSeen = now
	return s
}

func (st *sessionStore) delete(id string) {
	st.mu.Lock()
	delete(st.m, sessionKey(id))
	st.mu.Unlock()
}

func (st *sessionStore) sweepLocked(now time.Time) {
	for k, s := range st.m {
		if !now.Before(s.expires) || (st.idle > 0 && now.Sub(s.lastSeen) >= st.idle) {
			delete(st.m, k)
		}
	}
}
