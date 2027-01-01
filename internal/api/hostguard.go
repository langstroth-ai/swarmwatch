package api

import (
	"net/http"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

// RequireLoopbackHost answers only requests whose Host names the loopback
// interface (localhost, 127.0.0.0/8, ::1) or one of pinned. Wrap a
// loopback-bound listener in it: otherwise a web page whose DNS name
// re-resolves to 127.0.0.1 (DNS rebinding) is same-origin with the API and
// can read everything it serves. pinned are names an operator vouched for
// (proxy mode's -auth-proxy-hosts, -allowed-hosts: a reverse proxy in
// front forwards its own name as Host); an attacker's rebinding name can't
// be one of them.
func RequireLoopbackHost(h http.Handler, pinned ...string) http.Handler {
	return auth.RequireHost(h, auth.LoopbackOrAllowed(pinned), "host not allowed on a loopback listener")
}

// RequireKnownHost guards a listener that answers without credentials
// (-auth-mode none) on a non-loopback address: only loopback names, IP
// addresses and the allowed names (-allowed-hosts; the chart passes its
// Service names) are answered, so a DNS-rebinding page is refused.
func RequireKnownHost(h http.Handler, allowed ...string) http.Handler {
	return auth.RequireHost(h, auth.KnownHost(allowed), "host not allowed: add it to -allowed-hosts")
}
