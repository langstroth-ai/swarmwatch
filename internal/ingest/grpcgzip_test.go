package ingest_test

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// gzipSpan is an OTLP trace export carrying one span with a pad-byte
// attribute, protobuf-encoded (uncompressed).
func gzipSpan(t *testing.T, pad int) []byte {
	t.Helper()
	td := ptrace.NewTraces()
	sp := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{1})
	sp.SetSpanID(pcommon.SpanID{1})
	sp.Attributes().PutStr("pad", strings.Repeat("A", pad))
	b, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// OTLP exporters (the collector's by default) compress gRPC with gzip, so
// the receiver must accept it, and the message limit must bound the
// decompressed size: a few hundred KiB of gzip that inflates to 64 MiB is
// refused with RESOURCE_EXHAUSTED after reading at most the limit, not
// inflated in full.
func TestGRPCGzipDecompressedSizeLimit(t *testing.T) {
	const limit = 1 << 20
	sink := &countSink{}
	grpcAddr, _ := startWith(t, ingest.Config{MaxBodyBytes: limit}, sink)
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	const method = "/opentelemetry.proto.collector.trace.v1.TraceService/Export"
	gz := grpc.UseCompressor("gzip")

	var out []byte
	if err := conn.Invoke(context.Background(), method, gzipSpan(t, 1024), &out, grpc.ForceCodec(rawCodec{}), gz); err != nil {
		t.Fatalf("small gzip request: %v", err)
	}
	if sink.spans != 1 {
		t.Fatalf("small gzip request: %d spans stored, want 1", sink.spans)
	}

	bomb := gzipSpan(t, 64<<20)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	err = conn.Invoke(context.Background(), method, bomb, &out, grpc.ForceCodec(rawCodec{}), gz)
	runtime.ReadMemStats(&after)
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("gzip bomb: %v, want ResourceExhausted", err)
	}
	if sink.spans != 1 {
		t.Errorf("gzip bomb reached the sink")
	}
	// Client compression and the server's bounded read cost a few MiB; a
	// full inflate would cost at least 64 MiB more.
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 32<<20 {
		t.Errorf("rejecting the gzip bomb allocated %d MiB", grew>>20)
	}
}
