package ingest_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

type panicSink struct{}

func (panicSink) ConsumeTraces(context.Context, ptrace.Traces) error    { panic("boom") }
func (panicSink) ConsumeMetrics(context.Context, pmetric.Metrics) error { panic("boom") }
func (panicSink) ConsumeLogs(context.Context, plog.Logs) error          { panic("boom") }

// grpc-go does not recover handler panics: one bad record that trips a
// bug anywhere in normalize, redact or the store would kill the whole
// process (net/http recovers per request; gRPC must too).
func TestGRPCHandlerPanicDoesNotKillServer(t *testing.T) {
	grpcAddr, _ := startWith(t, ingest.Config{}, panicSink{})
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := ptraceotlp.NewExportRequest()
	if err := req.UnmarshalProto(oneSpan(true)); err != nil {
		t.Fatal(err)
	}
	cl := ptraceotlp.NewGRPCClient(conn)
	for i := 0; i < 2; i++ {
		if _, err := cl.Export(context.Background(), req); status.Code(err) != codes.Internal {
			t.Fatalf("call %d: %v, want Internal", i, err)
		}
	}
}
