package ingest_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

func postStatus(t *testing.T, url, auth string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/logs", bytes.NewReader(nil))
	req.Header.Set("Content-Type", "application/x-protobuf")
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Revoking a per-source token (deleting its Secret key) or adding one takes
// effect on a running receiver, without a restart.
func TestSetTokensRevokesAndAddsLive(t *testing.T) {
	r := ingest.New(ingest.Config{GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0",
		Tokens: map[string]string{"a": "a-tok", "b": "b-tok"}}, &countSink{}, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Shutdown(context.Background()) })
	url := r.Addrs()[1]
	if got := postStatus(t, url, "b-tok"); got != http.StatusOK {
		t.Fatalf("b before revoke: %d", got)
	}
	if err := r.SetTokens("", map[string]string{"a": "a-tok", "c": "c-tok"}); err != nil {
		t.Fatal(err)
	}
	for tok, want := range map[string]int{"a-tok": 200, "b-tok": 401, "c-tok": 200, "": 401} {
		if got := postStatus(t, url, tok); got != want {
			t.Errorf("token %q after reload: %d, want %d", tok, got, want)
		}
	}
	if !strings.Contains(strings.Join(r.Sources(), ","), "c") {
		t.Errorf("sources = %v", r.Sources())
	}
}

// A reload must never switch authentication off: an empty set is refused
// and the previous tokens stay in force.
func TestSetTokensNeverDisablesAuth(t *testing.T) {
	r := ingest.New(ingest.Config{GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", Token: "shared"}, &countSink{}, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Shutdown(context.Background()) })
	if err := r.SetTokens("", map[string]string{"x": ""}); err == nil {
		t.Fatal("empty token set accepted")
	}
	url := r.Addrs()[1]
	if got := postStatus(t, url, ""); got != http.StatusUnauthorized {
		t.Fatalf("no token after a refused reload: %d", got)
	}
	if got := postStatus(t, url, "shared"); got != http.StatusOK {
		t.Fatalf("shared token after a refused reload: %d", got)
	}
}
