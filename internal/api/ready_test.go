package api_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// Readiness turns false while draining (SIGTERM), so the Service stops
// routing to the pod; liveness stays up so the kubelet doesn't kill the
// drain.
func TestReadyzFollowsDrain(t *testing.T) {
	st, err := sqlite.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var ready atomic.Bool
	ready.Store(true)
	srv := httptest.NewServer((&api.Server{Store: st, Ready: ready.Load}).Handler())
	defer srv.Close()
	get := func(p string) int {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := get("/api/v1/readyz"); c != 200 {
		t.Fatalf("ready: %d", c)
	}
	ready.Store(false)
	if c := get("/api/v1/readyz"); c != http.StatusServiceUnavailable {
		t.Fatalf("draining: %d, want 503", c)
	}
	if c := get("/api/v1/healthz"); c != 200 {
		t.Fatalf("liveness while draining: %d", c)
	}
}
