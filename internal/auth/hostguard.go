package auth

import (
	"net"
	"net/http"
	"strings"
)

// DNS rebinding: a web page on an attacker's name that re-resolves to this
// server's address is same-origin with it, so the page can read whatever
// the server answers without credentials. An attacker cannot make the
// Host header anything but their own DNS name, so a server that answers
// only on names it knows (and on IP addresses, which cannot be rebound)
// is safe. The guards below are for listeners that answer without
// credentials: a loopback listener, and -auth-mode none.

// LoopbackHost reports whether a Host header names the loopback interface
// (localhost, *.localhost, 127.0.0.0/8, ::1).
func LoopbackHost(hostport string) bool {
	host, _ := splitHost(hostport)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// IPHost reports whether a Host header is an IP address (with or without a
// port). Probes, Prometheus and kubectl port-forward use these; no DNS
// name is involved, so they cannot be rebound.
func IPHost(hostport string) bool {
	host, _ := splitHost(hostport)
	return net.ParseIP(strings.Trim(host, "[]")) != nil
}

// RequireHost answers only requests whose Host passes ok; others get 421
// Misdirected Request with msg.
func RequireHost(h http.Handler, ok func(host string) bool, msg string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok(r.Host) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusMisdirectedRequest)
			_, _ = w.Write([]byte(`{"error":"` + msg + `"}` + "\n"))
			return
		}
		h.ServeHTTP(w, r)
	})
}

// LoopbackOrAllowed accepts loopback names and the allowed names (host,
// or host:port).
func LoopbackOrAllowed(allowed []string) func(string) bool {
	return func(h string) bool { return LoopbackHost(h) || hostAllowed(h, allowed) }
}

// KnownHost accepts loopback names, IP addresses and the allowed names: the
// rule for an unauthenticated (-auth-mode none) listener on a non-loopback
// address, e.g. behind a ClusterIP Service or a port-forward.
func KnownHost(allowed []string) func(string) bool {
	return func(h string) bool { return LoopbackHost(h) || IPHost(h) || hostAllowed(h, allowed) }
}
