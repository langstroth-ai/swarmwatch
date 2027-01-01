package ingest_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

type countSink struct {
	mu                  sync.Mutex
	spans, points, logs int
}

func (c *countSink) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spans += td.SpanCount()
	return nil
}

func (c *countSink) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.points += md.DataPointCount()
	return nil
}

func (c *countSink) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logs += ld.LogRecordCount()
	return nil
}

func start(t *testing.T, token string) (*ingest.Receiver, *countSink, string, string) {
	t.Helper()
	sink := &countSink{}
	r := ingest.New(ingest.Config{GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", Token: token}, sink, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Shutdown(context.Background()) })
	a := r.Addrs()
	return r, sink, strings.TrimPrefix(a[0], "grpc://"), a[1]
}

func tracesFixture(t *testing.T) ptrace.Traces {
	t.Helper()
	acc := &traceCollector{td: ptrace.NewTraces()}
	if err := ingest.ReplayFile(context.Background(), testfixtures.OTLP(testfixtures.CopilotTaskSubagent), acc); err != nil {
		t.Fatal(err)
	}
	return acc.td
}

type traceCollector struct{ td ptrace.Traces }

func (c *traceCollector) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	td.ResourceSpans().MoveAndAppendTo(c.td.ResourceSpans())
	return nil
}
func (c *traceCollector) ConsumeMetrics(context.Context, pmetric.Metrics) error { return nil }
func (c *traceCollector) ConsumeLogs(context.Context, plog.Logs) error          { return nil }

func TestHTTPJSONAndProtobuf(t *testing.T) {
	_, sink, _, httpURL := start(t, "")
	td := tracesFixture(t)
	req := ptraceotlp.NewExportRequestFromTraces(td)
	js, _ := req.MarshalJSON()
	pb, _ := req.MarshalProto()
	for ct, body := range map[string][]byte{"application/json": js, "application/x-protobuf": pb} {
		resp, err := http.Post(httpURL+"/v1/traces", ct, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", ct, resp.StatusCode)
		}
	}
	if sink.spans != 2*td.SpanCount() {
		t.Errorf("spans = %d, want %d", sink.spans, 2*td.SpanCount())
	}
}

func TestGRPCWithToken(t *testing.T) {
	_, sink, grpcAddr, _ := start(t, "s3cret")
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := ptraceotlp.NewGRPCClient(conn)
	td := tracesFixture(t)
	if _, err := client.Export(context.Background(), ptraceotlp.NewExportRequestFromTraces(td)); err == nil {
		t.Fatal("expected unauthenticated error without token")
	}
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer s3cret")
	if _, err := client.Export(ctx, ptraceotlp.NewExportRequestFromTraces(td)); err != nil {
		t.Fatal(err)
	}
	if sink.spans != td.SpanCount() {
		t.Errorf("spans = %d, want %d", sink.spans, td.SpanCount())
	}
}

func TestHTTPRejectsBadToken(t *testing.T) {
	_, _, _, httpURL := start(t, "s3cret")
	resp, err := http.Post(httpURL+"/v1/logs", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", resp.StatusCode)
	}
}
