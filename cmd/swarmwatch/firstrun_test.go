package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/api"
)

// The connect commands must name an endpoint senders can use: https when
// OTLP serves TLS, the advertised URL when the operator set one, and a
// reach that does not claim "this machine" for a wildcard bind.
func TestFillOTLPSetup(t *testing.T) {
	cases := []struct {
		name             string
		addrs            []string
		tls              bool
		advG, advH       string
		grpc, http       string // host:port
		grpcURL, httpURL string
		reach            string
	}{
		{"laptop", []string{"grpc://127.0.0.1:4317", "http://127.0.0.1:4318"}, false, "", "",
			"127.0.0.1:4317", "127.0.0.1:4318", "http://127.0.0.1:4317", "http://127.0.0.1:4318", reachLoopback},
		{"pod", []string{"grpc://[::]:4317", "http://[::]:4318"}, false, "", "",
			"127.0.0.1:4317", "127.0.0.1:4318", "http://127.0.0.1:4317", "http://127.0.0.1:4318", reachUnspecified},
		{"hub with TLS", []string{"grpc://0.0.0.0:4317", "https://0.0.0.0:4318"}, true, "", "",
			"127.0.0.1:4317", "127.0.0.1:4318", "https://127.0.0.1:4317", "https://127.0.0.1:4318", reachUnspecified},
		{"one address", []string{"grpc://192.0.2.5:4317"}, true, "", "",
			"192.0.2.5:4317", "", "https://192.0.2.5:4317", "", reachNetwork},
		{"advertised", []string{"grpc://[::]:4317", "http://[::]:4318"}, false,
			"http://sw.ns.svc.cluster.local:4317", "http://sw.ns.svc.cluster.local:4318",
			"127.0.0.1:4317", "127.0.0.1:4318", "http://sw.ns.svc.cluster.local:4317", "http://sw.ns.svc.cluster.local:4318", reachAdvertised},
	}
	for _, c := range cases {
		var s api.Setup
		fillOTLPSetup(&s, c.addrs, c.tls, c.advG, c.advH)
		if s.OTLPGRPC != c.grpc || s.OTLPHTTP != c.http || s.OTLPGRPCURL != c.grpcURL || s.OTLPHTTPURL != c.httpURL || s.Reach != c.reach {
			t.Errorf("%s: got %+v", c.name, s)
		}
	}
}

func TestParseAdvertise(t *testing.T) {
	good := map[string]string{
		"":                             "",
		"https://hub.example.lan:4317": "https://hub.example.lan:4317",
		"http://sw.ns.svc:4318/":       "http://sw.ns.svc:4318",
		"https://[fd00::1]:4317":       "https://[fd00::1]:4317",
		"http://10.0.0.5:4318":         "http://10.0.0.5:4318",
	}
	for in, want := range good {
		if got, err := parseAdvertise("otlp-advertise-grpc", in); err != nil || got != want {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"hub:4317", "grpc://hub:4317", "https://", "https://u:secret@hub:4318", "https://hub:4318/v1/traces", "https://hub:4318?x=1",
		// Pasted into shell commands: no metacharacters in the host, a numeric port.
		"https://a$(id)b:4317", "https://hub`id`:4317", "https://hub;id:4317", "https://hub:43x7", "https://hub:99999", "https://-hub:4317"} {
		if _, err := parseAdvertise("otlp-advertise-http", in); err == nil {
			t.Errorf("%q accepted", in)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: error repeats the credentials: %v", in, err)
		}
	}
}

func TestNextLinesUseSenderURL(t *testing.T) {
	var b strings.Builder
	writeNext(&b, nextInfo{ui: "http://127.0.0.1:7317", grpc: "https://hub.example.lan:4317", reach: reachAdvertised, empty: true, opened: true})
	if s := b.String(); !strings.Contains(s, "env -grpc https://hub.example.lan:4317 claude-code") || strings.Contains(s, "advertise") {
		t.Errorf("advertised:\n%s", s)
	}
	b.Reset()
	writeNext(&b, nextInfo{ui: "http://127.0.0.1:7317", grpc: "http://127.0.0.1:4317", reach: reachUnspecified, empty: true, opened: true})
	if s := b.String(); !strings.Contains(s, "-otlp-advertise-grpc") {
		t.Errorf("wildcard bind without advertise hint:\n%s", s)
	}
}

func TestServeRefusesBadAdvertise(t *testing.T) {
	err := runServe(t.Context(), []string{"-data-dir", t.TempDir(), "-otlp-advertise-http", "https://u:p@hub:4318"}, &strings.Builder{})
	var ue usageError
	if !errors.As(err, &ue) {
		t.Errorf("err = %v, want a usage error", err)
	}
}
