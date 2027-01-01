package ingest_test

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// A gRPC client that opens an Export stream and never sends the message
// holds an in-flight slot. The slot is bounded by ReadTimeout: once it
// passes, the stream is cancelled and the slot freed, so MaxInFlight such
// clients cannot lock every exporter out (gRPC slowloris).
func TestGRPCStalledMessageReleasesSlot(t *testing.T) {
	grpcAddr, _ := startWith(t, ingest.Config{MaxInFlight: 1, ReadTimeout: 300 * time.Millisecond}, &countSink{})
	stall, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer stall.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Headers only: the unary Export never gets its message.
	st, err := stall.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true},
		"/opentelemetry.proto.collector.trace.v1.TraceService/Export")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	good, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer good.Close()
	req := ptraceotlp.NewExportRequest()
	if err := req.UnmarshalProto(oneSpan(true)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, cc := context.WithTimeout(context.Background(), time.Second)
		_, err := ptraceotlp.NewGRPCClient(good).Export(c, req)
		cc()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot still held by a stalled stream after 3s: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The stalled stream was cancelled by the server.
	if err := st.RecvMsg(new(struct{})); err == nil {
		t.Error("stalled stream still open")
	}
}
