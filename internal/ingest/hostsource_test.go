package ingest_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// resSink keeps the resource attributes the sink saw.
type resSink struct {
	mu   sync.Mutex
	seen []map[string]any
}

func (s *resSink) keep(m pcommon.Map) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, m.AsRaw())
}

func (s *resSink) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		s.keep(td.ResourceSpans().At(i).Resource().Attributes())
	}
	return nil
}
func (s *resSink) ConsumeMetrics(context.Context, pmetric.Metrics) error { return nil }
func (s *resSink) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	for i := 0; i < ld.ResourceLogs().Len(); i++ {
		s.keep(ld.ResourceLogs().At(i).Resource().Attributes())
	}
	return nil
}

func (s *resSink) last() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.seen) == 0 {
		return nil
	}
	return s.seen[len(s.seen)-1]
}

// The Resource hook sees the name of the per-source token that
// authenticated the request, on HTTP and gRPC, and "" for the shared one;
// the sender cannot choose it with a header.
func TestResourceHookGetsTokenSource(t *testing.T) {
	sink := &resSink{}
	hook := func(source string, m pcommon.Map) { m.PutStr("seen.source", source) }
	grpcAddr, httpURL := startWith(t, ingest.Config{Token: "shared", Tokens: map[string]string{"macbook": "m-tok"}, Resource: hook}, sink)

	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("service.name", "x")
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("e")
	body, err := plogotlp.NewExportRequestFromLogs(logs).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ token, want string }{{"m-tok", "macbook"}, {"shared", ""}} {
		req, _ := http.NewRequest(http.MethodPost, httpURL+"/v1/logs", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/x-protobuf")
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("X-Swarmwatch-Source", "ci") // a header names nothing
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("http %s: %d", tc.token, resp.StatusCode)
		}
		if got := sink.last()["seen.source"]; got != tc.want {
			t.Errorf("http token %s: source %v, want %q", tc.token, got, tc.want)
		}
	}

	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	sp := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{1})
	sp.SetSpanID(pcommon.SpanID{1})
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer m-tok")
	if _, err := ptraceotlp.NewGRPCClient(conn).Export(ctx, ptraceotlp.NewExportRequestFromTraces(td)); err != nil {
		t.Fatal(err)
	}
	if got := sink.last()["seen.source"]; got != "macbook" {
		t.Errorf("grpc: source %v, want macbook", got)
	}
}
