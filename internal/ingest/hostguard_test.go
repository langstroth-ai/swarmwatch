package ingest_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

func postHost(t *testing.T, url, host, token string, body []byte) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Content-Type", "application/x-protobuf")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// An unauthenticated loopback OTLP/HTTP listener answers only on loopback
// names and the allowed ones, so a DNS-rebinding page cannot post
// telemetry. With an ingest token the token is the guard.
func TestLoopbackOTLPHTTPRefusesRebindingHost(t *testing.T) {
	sink := &countSink{}
	_, url := startWith(t, ingest.Config{AllowedHosts: []string{"laptop.tailnet.example"}}, sink)
	for host, want := range map[string]int{
		"127.0.0.1":                   http.StatusOK,
		"localhost:4318":              http.StatusOK,
		"laptop.tailnet.example":      http.StatusOK,
		"attacker.example:4318":       http.StatusMisdirectedRequest,
		"laptop.tailnet.example.evil": http.StatusMisdirectedRequest,
	} {
		if got := postHost(t, url+"/v1/traces", host, "", oneSpan(true)); got != want {
			t.Errorf("Host %q: %d, want %d", host, got, want)
		}
	}
	_, url = startWith(t, ingest.Config{Token: "ingest-token-0123456789abcdef"}, &countSink{})
	if got := postHost(t, url+"/v1/traces", "gw.example", "ingest-token-0123456789abcdef", oneSpan(true)); got != http.StatusOK {
		t.Errorf("token-protected listener behind a named proxy: %d", got)
	}
}
