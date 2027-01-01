package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// serve refuses auth mode none on a non-loopback listener unless told the
// port is private, and refuses the role-less -api-token next to real
// identities. Both fail before anything is opened.
func TestServeAuthStartupRefusals(t *testing.T) {
	t.Setenv("SWARMWATCH_AUTH_MODE", "")
	t.Setenv("SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED", "")
	t.Setenv("SWARMWATCH_API_TOKEN", "")
	dir := t.TempDir()
	tokens := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokens, "me"), []byte("admin:"+strings.Repeat("a", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-listen=0.0.0.0:0"}, "auth mode none on a non-loopback listener"},
		{[]string{"-listen=0.0.0.0:0", "-auth-mode=none"}, "auth mode none on a non-loopback listener"},
		{[]string{"-listen=0.0.0.0:0", "-auth-mode=token", "-auth-tokens-dir=" + tokens, "-api-token=x"}, "-api-token"},
		{[]string{"-auth-mode=bogus"}, "unknown auth mode"},
		{[]string{"-auth-mode=token"}, "-auth-tokens-dir"},
		{[]string{"-auth-mode=proxy"}, "-auth-proxy-cidrs"},
		{[]string{"-auth-mode=oidc"}, "-auth-oidc-issuer"},
	} {
		args := append([]string{"-data-dir=" + dir, "-db=:memory:", "-otlp-grpc=", "-otlp-http="}, c.args...)
		err := runServe(context.Background(), args, io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err %v, want %q", c.args, err, c.want)
		}
	}
}

func TestServeAllowUnauthenticatedOverride(t *testing.T) {
	f := authFlags{mode: "none", allowUnauth: true}
	if _, err := f.check(false, ""); err != nil {
		t.Errorf("explicit override refused: %v", err)
	}
	f = authFlags{mode: "none"}
	if _, err := f.check(true, "tok"); err != nil {
		t.Errorf("loopback none with -api-token refused: %v", err)
	}
}

// With auth on, the probes stay open (healthz without the version), and
// /metrics, self-metrics included, needs the metrics token or a viewer.
func TestServeAuthProbesAndMetrics(t *testing.T) {
	t.Setenv("SWARMWATCH_AUTH_MODE", "")
	t.Setenv("SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED", "")
	t.Setenv("SWARMWATCH_API_TOKEN", "")
	dir := t.TempDir()
	tokens := t.TempDir()
	viewer := strings.Repeat("v", 32)
	if err := os.WriteFile(filepath.Join(tokens, "me"), []byte("viewer:"+viewer), 0o600); err != nil {
		t.Fatal(err)
	}
	metricsTok := strings.Repeat("m", 32)
	mfile := filepath.Join(t.TempDir(), "metrics")
	if err := os.WriteFile(mfile, []byte(metricsTok), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &lockedBuffer{}
	errc := make(chan error, 1)
	go func() {
		errc <- runServe(ctx, []string{"-data-dir", dir, "-listen", "127.0.0.1:0", "-otlp-grpc", "", "-otlp-http", "",
			"-alert-interval", "0", "-claims-interval", "0", "-shutdown-delay", "0",
			"-auth-mode=token", "-auth-tokens-dir=" + tokens, "-metrics-token-file=" + mfile}, out)
	}()
	re := regexp.MustCompile(`ui/api  (http://\S+)`)
	var api string
	for i := 0; i < 200 && api == ""; i++ {
		if m := re.FindStringSubmatch(out.String()); m != nil {
			api = m[1]
		}
		time.Sleep(25 * time.Millisecond)
	}
	if api == "" {
		t.Fatalf("serve did not start: %q", out.String())
	}
	get := func(path, bearer string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, api+path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if c, _ := get("/api/v1/readyz", ""); c != 200 {
		t.Errorf("readyz without credentials: %d, want 200", c)
	}
	if c, b := get("/api/v1/healthz", ""); c != 200 || strings.Contains(b, "version") {
		t.Errorf("healthz without credentials: %d %s", c, b)
	}
	if c, _ := get("/metrics", ""); c != 401 {
		t.Errorf("/metrics without credentials: %d, want 401", c)
	}
	if c, _ := get("/metrics", "wrong"); c != 401 {
		t.Errorf("/metrics with a bad token: %d, want 401", c)
	}
	for _, tok := range []string{metricsTok, viewer} {
		c, b := get("/metrics", tok)
		if c != 200 {
			t.Errorf("/metrics: %d, want 200", c)
			continue
		}
		for _, want := range []string{"swarmwatch_disk_low 0", "swarmwatch_ingest_inflight_limit", `swarmwatch_build_info{version="dev"} 1`} {
			if !strings.Contains(b, want) {
				t.Errorf("/metrics lacks self-metric %q", want)
			}
		}
	}
	if c, _ := get("/api/v1/runs", metricsTok); c == 200 {
		t.Error("the metrics token reads the API")
	}
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}
}
