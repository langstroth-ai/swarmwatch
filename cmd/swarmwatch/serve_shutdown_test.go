package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/datadir"
)

// lockedBuffer is a goroutine-safe writer for serve's stdout.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func agentSpan(tid string) string {
	now := fmt.Sprint(time.Now().UnixNano())
	return `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"t-agent"}}]},"scopeSpans":[{"scope":{"name":"t"},"spans":[{"traceId":"` + tid +
		`","spanId":"0102030405060708","name":"invoke_agent t","kind":1,"startTimeUnixNano":"` + now + `","endTimeUnixNano":"` + now +
		`","attributes":[{"key":"gen_ai.conversation.id","value":{"stringValue":"sess-` + tid + `"}},{"key":"gen_ai.operation.name","value":{"stringValue":"invoke_agent"}},{"key":"gen_ai.agent.name","value":{"stringValue":"t"}}]}]}]}]}`
}

// SIGTERM: readiness drops, ingest drains, then the assembler flushes (the
// span below is only assembled by the final flush: the debounce is an hour)
// and the WAL is checkpointed before exit; the data-directory lock is free.
func TestServeGracefulShutdown(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &lockedBuffer{}
	errc := make(chan error, 1)
	go func() {
		errc <- runServe(ctx, []string{"-data-dir", dir, "-listen", "127.0.0.1:0", "-otlp-grpc", "", "-otlp-http", "127.0.0.1:0",
			"-assemble-debounce", "1h", "-alert-interval", "0", "-claims-interval", "0", "-shutdown-delay", "300ms",
			"-backup-dir", filepath.Join(dir, "backups")}, out)
	}()
	re := regexp.MustCompile(`ui/api  (http://\S+)[\s\S]*otlp    (http://\S+)`)
	var api, otlp string
	for i := 0; i < 200 && api == ""; i++ {
		if m := re.FindStringSubmatch(out.String()); m != nil {
			api, otlp = m[1], m[2]
		}
		time.Sleep(25 * time.Millisecond)
	}
	if api == "" {
		t.Fatalf("serve did not start: %q", out.String())
	}
	status := func(u string) int {
		resp, err := http.Get(u)
		if err != nil {
			return -1
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := status(api + "/api/v1/readyz"); c != 200 {
		t.Fatalf("readyz before shutdown: %d", c)
	}
	tid := "0af7651916cd43dd8448eb211c80319c"
	resp, err := http.Post(otlp+"/v1/traces", "application/json", strings.NewReader(agentSpan(tid)))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ingest: %d", resp.StatusCode)
	}
	// The server's own health is on /metrics.
	mresp, err := http.Get(api + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	mb, _ := io.ReadAll(mresp.Body)
	mresp.Body.Close()
	for _, want := range []string{
		`swarmwatch_ingest_requests_accepted_total{signal="traces"} 1`,
		"swarmwatch_ingest_inflight_limit 64",
		"swarmwatch_assembly_pending_sessions 1", // debounced for an hour
		"swarmwatch_db_size_bytes ",
		"swarmwatch_disk_free_bytes ",
		"swarmwatch_disk_low 0",
		"swarmwatch_backup_interval_seconds 21600",
		"swarmwatch_backup_last_success_timestamp_seconds ",
		`swarmwatch_build_info{version="dev"} 1`,
	} {
		if !strings.Contains(string(mb), want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
	cancel() // SIGTERM
	time.Sleep(100 * time.Millisecond)
	if c := status(api + "/api/v1/readyz"); c != http.StatusServiceUnavailable {
		t.Errorf("readyz while draining: %d, want 503", c)
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}
	db := filepath.Join(dir, "swarmwatch.db")
	if fi, err := os.Stat(db + "-wal"); err == nil && fi.Size() > 0 {
		t.Errorf("WAL not checkpointed: %d bytes", fi.Size())
	}
	ids := runIDs(t, db)
	if len(ids) == 0 {
		t.Fatal("the span was never assembled: no final flush after draining")
	}
	l, err := datadir.Acquire(dir)
	if err != nil {
		t.Fatalf("lock still held after exit: %v", err)
	}
	l.Release()
}
