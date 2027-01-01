package auth

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// bucket is a token bucket: burst tokens, refilled at one per every.
type bucket struct {
	tokens float64
	last   time.Time
}

// limiter rate-limits login attempts per client (an IPv4 address or an
// IPv6 /64). There is deliberately no global bucket: it would let anyone
// spread over many addresses lock every other user out of signing in, and
// it buys nothing against guessing, since tokens are at least 128 bits and
// bearer requests are not rate limited anyway.
type limiter struct {
	burst float64
	every time.Duration
	now   func() time.Time

	mu  sync.Mutex
	per map[string]*bucket
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{burst: 10, every: 6 * time.Second, now: now, per: map[string]*bucket{}}
}

// limitKey is the bucket a client address is charged to: IPv4 addresses
// one by one, IPv6 by /64 (what one host or customer is routinely given).
func limitKey(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil || !a.Is6() {
		return addr
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

// take spends one token for key; when none is left it returns false and how
// long until one is.
func (l *limiter) take(key string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.per) > 10_000 {
		for k, b := range l.per { // drop buckets that have refilled
			if now.Sub(b.last) > time.Duration(l.burst)*l.every {
				delete(l.per, k)
			}
		}
	}
	b := l.per[key]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.per[key] = b
	}
	refill(b, now, l.burst, l.every)
	if b.tokens < 1 {
		return false, wait(b, l.every)
	}
	b.tokens--
	return true, 0
}

func refill(b *bucket, now time.Time, burst float64, every time.Duration) {
	if el := now.Sub(b.last); el > 0 {
		b.tokens = math.Min(burst, b.tokens+float64(el)/float64(every))
		b.last = now
	}
}

func wait(b *bucket, every time.Duration) time.Duration {
	return time.Duration((1 - b.tokens) * float64(every))
}

// clientAddr is the address a login attempt is charged to: the TCP peer,
// or, when the peer is a trusted proxy, the right-most X-Forwarded-For hop
// that is not itself a trusted proxy.
func clientAddr(r *http.Request, trusted []netip.Prefix) string {
	peer := peerAddr(r)
	if !peer.IsValid() {
		return r.RemoteAddr
	}
	if !inPrefixes(peer, trusted) {
		return peer.String()
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		a = a.Unmap()
		if !inPrefixes(a, trusted) {
			return a.String()
		}
	}
	return peer.String()
}

// peerAddr is the TCP peer's address (never a header).
func peerAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ParseCIDRs parses a comma-separated list of CIDRs or bare addresses.
func ParseCIDRs(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, v := range SplitList(s) {
		if !strings.Contains(v, "/") {
			a, err := netip.ParseAddr(v)
			if err != nil {
				return nil, err
			}
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return nil, err
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 { // peers are compared unmapped
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// FailureLimiter slows down guessing a bearer token: every failed check
// costs the client (an IPv4 address or an IPv6 /64) one of 20 tokens,
// refilled at one per 3 s, and a client with none left is refused before
// its credential is even compared. Successful requests cost nothing, so a
// correctly configured sender is never limited.
type FailureLimiter struct{ l *limiter }

// NewFailureLimiter returns a FailureLimiter.
func NewFailureLimiter() *FailureLimiter { return newFailureLimiter(time.Now) }

func newFailureLimiter(now func() time.Time) *FailureLimiter {
	return &FailureLimiter{l: &limiter{burst: 20, every: 3 * time.Second, now: now, per: map[string]*bucket{}}}
}

// Blocked reports whether the client at addr (host or host:port) has used
// up its failures, and how long until it may try again.
func (f *FailureLimiter) Blocked(addr string) (bool, time.Duration) {
	if f == nil {
		return false, 0
	}
	key := limitKey(hostOnly(addr))
	now := f.l.now()
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	b := f.l.per[key]
	if b == nil {
		return false, 0
	}
	refill(b, now, f.l.burst, f.l.every)
	if b.tokens < 1 {
		return true, wait(b, f.l.every)
	}
	return false, 0
}

// Fail charges one failed check to the client at addr.
func (f *FailureLimiter) Fail(addr string) {
	if f != nil {
		f.l.take(limitKey(hostOnly(addr)))
	}
}

func hostOnly(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		addr = h
	}
	if a, err := netip.ParseAddr(addr); err == nil {
		return a.Unmap().String()
	}
	return addr
}
