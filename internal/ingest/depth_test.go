package ingest_test

import (
	"bytes"
	"context"
	"net/http"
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

// nestedJSON is an OTLP/JSON trace export whose one span attribute is a
// kvlist nested depth levels deep around a leaf string.
func nestedJSON(depth int, leaf string) []byte {
	v := strings.Repeat(`{"kvlistValue":{"values":[{"key":"k","value":`, depth) +
		`{"stringValue":"` + leaf + `"}` + strings.Repeat(`}]}}`, depth)
	return []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10",` +
		`"spanId":"0102030405060708","name":"x","attributes":[{"key":"a","value":` + v + `}]}]}]}]}`)
}

func postJSON(t *testing.T, url string, body []byte) int {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Attribute values nest (kvlist and array values), and every level costs a
// recursive call in decoding, size accounting and downstream processing.
// Nesting is capped at MaxAttrDepth like the other shape limits (400 /
// INVALID_ARGUMENT, nothing stored), and a deeply nested value can no
// longer slip past the byte budget: its size used to be measured through a
// JSON encoding that silently came out empty past 10,000 levels.
func TestAttributeNestingDepthLimited(t *testing.T) {
	sink := &countSink{}
	grpcAddr, httpURL := startWith(t, ingest.Config{}, sink)
	over := strings.Repeat("A", ingest.MaxRecordAttrBytes+1)

	for name, body := range map[string][]byte{
		"over the depth cap":              nestedJSON(ingest.MaxAttrDepth+1, "x"),
		"far over the cap, over budget":   nestedJSON(12000, over),
		"within the cap but over budget":  nestedJSON(8, over),
		"200k levels (decoder recursion)": nestedJSON(200000, "x"),
	} {
		if code := postJSON(t, httpURL+"/v1/traces", body); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}
	if sink.spans != 0 {
		t.Fatalf("over-deep attributes reached the sink: %d spans", sink.spans)
	}
	if code := postJSON(t, httpURL+"/v1/traces", nestedJSON(ingest.MaxAttrDepth, "x")); code != http.StatusOK {
		t.Errorf("nesting at the cap: status %d, want 200", code)
	}

	// gRPC: the same check answers INVALID_ARGUMENT. pdata's protobuf
	// decoder has its own recursion limit, so build a request that is
	// within it but over ours by nesting arrays (one decode level each).
	td := ptrace.NewTraces()
	sp := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{1})
	sp.SetSpanID(pcommon.SpanID{1})
	s := sp.Attributes().PutEmptySlice("a")
	for i := 0; i < ingest.MaxAttrDepth; i++ {
		s = s.AppendEmpty().SetEmptySlice()
	}
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = ptraceotlp.NewGRPCClient(conn).Export(context.Background(), ptraceotlp.NewExportRequestFromTraces(td))
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("gRPC over-deep attribute: %v, want InvalidArgument", err)
	}
}
