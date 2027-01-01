package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequireLoopbackHostAllowsLoopbackAndPinnedNamesOnly(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	guard := RequireLoopbackHost(ok, "box.tailnet.ts.net", "other.example:8443")

	for host, want := range map[string]int{
		"127.0.0.1:7317":          http.StatusOK,
		"localhost:7317":          http.StatusOK,
		"[::1]:7317":              http.StatusOK,
		"box.tailnet.ts.net":      http.StatusOK, // pinned without a port: any port
		"BOX.tailnet.ts.net.:443": http.StatusOK,
		"other.example:8443":      http.StatusOK,
		"other.example:9000":      http.StatusMisdirectedRequest, // pinned with a port: that port only
		"attacker.example":        http.StatusMisdirectedRequest, // a DNS-rebinding name
		"box.tailnet.ts.net.evil": http.StatusMisdirectedRequest,
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/healthz", nil)
		r.Host = host
		w := httptest.NewRecorder()
		guard.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: got %d, want %d", host, w.Code, want)
		}
	}
}

func TestRequireLoopbackHostWithoutPinsRefusesEveryOtherName(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = "box.tailnet.ts.net"
	w := httptest.NewRecorder()
	RequireLoopbackHost(ok).ServeHTTP(w, r)
	if w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("got %d, want 421", w.Code)
	}
}

// -auth-mode none on a non-loopback listener (the chart's single-user
// install behind a ClusterIP Service): loopback names, IP addresses and the
// allowed Service names are answered; a DNS-rebinding name is not.
func TestRequireKnownHostRefusesRebindingNames(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	guard := RequireKnownHost(ok, "swarmwatch-api", "swarmwatch-api.obs.svc", "swarmwatch-api.obs.svc.cluster.local")
	for host, want := range map[string]int{
		"localhost:7317":      http.StatusOK,
		"127.0.0.1:7317":      http.StatusOK,
		"10.42.0.17:7317":     http.StatusOK, // kubelet probe, Prometheus
		"[fd00::17]:7317":     http.StatusOK,
		"swarmwatch-api:7317": http.StatusOK,
		"swarmwatch-api.obs.svc.cluster.local.:7317": http.StatusOK,
		"attacker.example":                           http.StatusMisdirectedRequest,
		"swarmwatch-api.attacker.example":            http.StatusMisdirectedRequest,
		"":                                           http.StatusMisdirectedRequest,
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil)
		r.Host = host
		w := httptest.NewRecorder()
		guard.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: got %d, want %d", host, w.Code, want)
		}
	}
}
