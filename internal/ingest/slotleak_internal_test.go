package ingest

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type nopSink struct{}

func (nopSink) ConsumeTraces(context.Context, ptrace.Traces) error    { return nil }
func (nopSink) ConsumeMetrics(context.Context, pmetric.Metrics) error { return nil }
func (nopSink) ConsumeLogs(context.Context, plog.Logs) error          { return nil }

// A gRPC request whose deadline has already passed when grpc-go checks it
// (right after the tap) is aborted before any handler or stats callback
// runs. The tap had taken an in-flight slot for it, so a client sending
// grpc-timeout: 1n could leak every slot and refuse all ingest until a
// restart.
func TestGRPCExpiredDeadlineDoesNotLeakSlot(t *testing.T) {
	r := New(Config{GRPCAddr: "127.0.0.1:0", MaxInFlight: 2}, nopSink{}, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Shutdown(context.Background())
	addr := r.Addrs()[0][len("grpc://"):]
	const method = "/opentelemetry.proto.collector.trace.v1.TraceService/Export"

	protos := new(http.Protocols)
	protos.SetUnencryptedHTTP2(true) // h2c, prior knowledge
	tr := &http.Transport{Protocols: protos}
	defer tr.CloseIdleConnections()
	for i := 0; i < 10; i++ {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+method, bytes.NewReader([]byte{0, 0, 0, 0, 0}))
		req.Header.Set("content-type", "application/grpc")
		req.Header.Set("te", "trailers")
		req.Header.Set("grpc-timeout", "1n")
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(r.slots); n != 0 {
		t.Fatalf("%d in-flight slots still held after expired requests ended", n)
	}

	c, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	td := ptrace.NewTraces()
	sp := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{1})
	sp.SetSpanID(pcommon.SpanID{1})
	one, _ := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	var out []byte
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Invoke(ctx, method, one, &out, grpc.ForceCodec(rawCodec{})); err != nil {
		t.Fatalf("a normal export after expired ones: %v", err)
	}
}
