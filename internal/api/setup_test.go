package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func TestSetupAndDemoClear(t *testing.T) {
	st, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// A real server: setup says where the receivers are; no clear endpoint.
	real := httptest.NewServer((&api.Server{Store: st, Setup: &api.Setup{OTLPGRPC: "127.0.0.1:4317", OTLPHTTP: "127.0.0.1:4318",
		OTLPGRPCURL: "https://hub.example.lan:4317", OTLPHTTPURL: "https://hub.example.lan:4318", Reach: "advertised"}}).Handler())
	defer real.Close()
	var s api.Setup
	if code := get(t, real, "/api/v1/setup", &s); code != 200 || s.Demo || s.OTLPGRPC != "127.0.0.1:4317" || s.IngestToken ||
		s.OTLPGRPCURL != "https://hub.example.lan:4317" || s.OTLPHTTPURL != "https://hub.example.lan:4318" || s.Reach != "advertised" {
		t.Fatalf("setup: %d %+v", code, s)
	}
	resp, err := http.Post(real.URL+"/api/v1/demo/clear", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("clear on a real server: %d, want 404", resp.StatusCode)
	}

	// No Setup at all: an empty one, never an error.
	bare := httptest.NewServer((&api.Server{Store: st}).Handler())
	defer bare.Close()
	if code := get(t, bare, "/api/v1/setup", &s); code != 200 {
		t.Errorf("setup without Setup: %d", code)
	}

	// A demo server: clear calls the hook (the server then stops).
	var cleared atomic.Int32
	done := make(chan struct{})
	demo := httptest.NewServer((&api.Server{Store: st, Setup: &api.Setup{Demo: true},
		ClearDemo: func() { cleared.Add(1); close(done) }}).Handler())
	defer demo.Close()
	if code := get(t, demo, "/api/v1/setup", &s); code != 200 || !s.Demo {
		t.Fatalf("demo setup: %d %+v", code, s)
	}
	resp, err = http.Post(demo.URL+"/api/v1/demo/clear", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("clear: %d", resp.StatusCode)
	}
	<-done
	if cleared.Load() != 1 {
		t.Errorf("clear hook ran %d times", cleared.Load())
	}
}
