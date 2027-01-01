package pipeline_test

import (
	"fmt"
	"runtime"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/langstroth-ai/swarmwatch/internal/normalize"
)

// MemoryPerRequestFactor is the documented bound on live heap per admitted
// OTLP request, as a multiple of its encoded size: the decoded pdata plus
// the normalised batch. Worst-case ingest memory is about
// max-in-flight × max-body × this factor (docs/adr/0006-resilience.md);
// the chart's defaults are sized from it.
const MemoryPerRequestFactor = 16

// The factor holds for an attribute-heavy request (many small attributes
// is the worst expansion: per-value overhead dominates).
func TestDecodedRequestMemoryBound(t *testing.T) {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "claude-code")
	ss := rs.ScopeSpans().AppendEmpty()
	for i := range 5000 {
		sp := ss.Spans().AppendEmpty()
		sp.SetTraceID(pcommon.TraceID{byte(i), byte(i >> 8), 1})
		sp.SetSpanID(pcommon.SpanID{byte(i), byte(i >> 8), 1})
		sp.SetName("chat")
		a := sp.Attributes()
		a.PutStr("session.id", "s1")
		for k := range 40 {
			a.PutStr(fmt.Sprintf("k%02d", k), "v")
		}
	}
	body, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	req := ptraceotlp.NewExportRequest()
	if err := req.UnmarshalProto(body); err != nil {
		t.Fatal(err)
	}
	b := normalize.TracesBatch(req.Traces())
	runtime.GC()
	runtime.ReadMemStats(&after)
	live := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	ratio := float64(live) / float64(len(body))
	t.Logf("encoded %d bytes, live after decode+normalise %d bytes (%.1fx), %d spans", len(body), live, ratio, len(b.Spans))
	runtime.KeepAlive(req)
	runtime.KeepAlive(b)
	if ratio > MemoryPerRequestFactor {
		t.Fatalf("%.1fx the encoded size, over the documented factor %d", ratio, MemoryPerRequestFactor)
	}
}
