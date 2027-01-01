package ingest_test

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

type sourceSink struct {
	mu   sync.Mutex
	seen []string
}

func (s *sourceSink) ConsumeTraces(context.Context, ptrace.Traces) error    { return nil }
func (s *sourceSink) ConsumeMetrics(context.Context, pmetric.Metrics) error { return nil }
func (s *sourceSink) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := ld.ResourceLogs().At(0).Resource().Attributes().Get(ingest.AttrIngestSource)
	if ok {
		s.seen = append(s.seen, v.Str())
	} else {
		s.seen = append(s.seen, "<none>")
	}
	return nil
}

// The authenticating token's source is stamped on every resource, and a
// sender cannot claim another source.
func TestIngestSourceIsStampedNotClaimed(t *testing.T) {
	const laptopTok, sharedTok = "laptop-token-0123456789abcdef01234", "shared-token-0123456789abcdef01234"
	sink := &sourceSink{}
	_, url := startWith(t, ingest.Config{Token: sharedTok, Tokens: map[string]string{"laptop": laptopTok}}, sink)
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr(ingest.AttrIngestSource, "gw") // a forged claim
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().SetEventName("swarmwatch.host.heartbeat")
	body, _ := plogotlp.NewExportRequestFromLogs(ld).MarshalProto()
	for _, tok := range []string{laptopTok, sharedTok} {
		if got := postWithToken(t, url+"/v1/logs", tok, body); got != http.StatusOK {
			t.Fatalf("post: %d", got)
		}
	}
	if len(sink.seen) != 2 || sink.seen[0] != "laptop" || sink.seen[1] != "<none>" {
		t.Errorf("sources seen %v, want [laptop <none>]", sink.seen)
	}
}
