package ingest_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// Resource attributes are copied onto every span, event and log record
// downstream, so a fat resource times many tiny records turns a request
// under the body limit into gigabytes of memory and attrs JSON. Requests
// over the attribute and record limits are rejected (400, not retried)
// before they reach the sink.
func TestAttributeAmplificationRejected(t *testing.T) {
	sink := &countSink{}
	grpcAddr, httpURL := startWith(t, ingest.Config{}, sink)

	fatResource := func(nAttrs, valLen, nSpans int) []byte {
		td := ptrace.NewTraces()
		rs := td.ResourceSpans().AppendEmpty()
		for i := 0; i < nAttrs; i++ {
			rs.Resource().Attributes().PutStr(fmt.Sprintf("k%d", i), strings.Repeat("v", valLen))
		}
		ss := rs.ScopeSpans().AppendEmpty()
		for i := 0; i < nSpans; i++ {
			sp := ss.Spans().AppendEmpty()
			sp.SetTraceID(pcommon.TraceID{1})
			sp.SetSpanID(pcommon.SpanID{byte(i), byte(i >> 8), byte(i >> 16), 1})
		}
		b, _ := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
		return b
	}
	for name, body := range map[string][]byte{
		"many resource attrs":  fatResource(5000, 1, 10),
		"large resource value": fatResource(1, 1<<20, 10),
		"too many spans":       fatResource(1, 1, ingest.DefaultMaxRecords+1),
	} {
		if r := post(t, httpURL+"/v1/traces", body); r.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, r.StatusCode)
		}
	}
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	lr := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	for i := 0; i < 5000; i++ {
		lr.Attributes().PutStr(fmt.Sprintf("k%d", i), "v")
	}
	b, _ := plogotlp.NewExportRequestFromLogs(ld).MarshalProto()
	if r := post(t, httpURL+"/v1/logs", b); r.StatusCode != http.StatusBadRequest {
		t.Errorf("many log attrs: status %d, want 400", r.StatusCode)
	}
	if sink.spans != 0 || sink.logs != 0 {
		t.Errorf("rejected data reached the sink: spans %d logs %d", sink.spans, sink.logs)
	}
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := ptraceotlp.NewExportRequest()
	if err := req.UnmarshalProto(fatResource(5000, 1, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := ptraceotlp.NewGRPCClient(conn).Export(context.Background(), req); status.Code(err) != codes.InvalidArgument {
		t.Errorf("gRPC many resource attrs: %v, want InvalidArgument", err)
	}
	if sink.spans != 0 {
		t.Errorf("gRPC rejected data reached the sink")
	}
	// A normal request still goes through.
	if r := post(t, httpURL+"/v1/traces", fatResource(20, 64, 100)); r.StatusCode != http.StatusOK {
		t.Errorf("normal request: %d", r.StatusCode)
	}
}
