package pipeline_test

import (
	"context"
	"encoding/binary"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

type traceGrab struct{ td []ptrace.Traces }

func (g *traceGrab) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	g.td = append(g.td, td)
	return nil
}
func (g *traceGrab) ConsumeMetrics(context.Context, pmetric.Metrics) error { return nil }
func (g *traceGrab) ConsumeLogs(context.Context, plog.Logs) error          { return nil }

// BenchmarkIngestSpans measures end-to-end span ingest (normalise, redact,
// SQLite write, session re-assembly) into an on-disk database. Each
// iteration replays the Claude Code fixture's traces as a new session.
// Acceptance 8 asks for >= 1k spans/s on a laptop; see the spans/s metric.
func BenchmarkIngestSpans(b *testing.B) {
	ctx := context.Background()
	g := &traceGrab{}
	if err := ingest.ReplayFile(ctx, testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents), g); err != nil {
		b.Fatal(err)
	}
	p, _ := newPipelineAt(b, b.TempDir()+"/bench.db")
	spans := 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, td := range g.td {
			c := ptrace.NewTraces()
			td.CopyTo(c)
			rewriteIDs(c, uint64(i))
			spans += c.SpanCount()
			if err := p.ConsumeTraces(ctx, c); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(spans)/b.Elapsed().Seconds(), "spans/s")
}

// rewriteIDs gives each replay a distinct trace id and session.
func rewriteIDs(td ptrace.Traces, n uint64) {
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		sss := rss.At(i).ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			spans := sss.At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				sp := spans.At(k)
				tid := sp.TraceID()
				binary.BigEndian.PutUint64(tid[8:], n)
				sp.SetTraceID(tid)
				sp.Attributes().PutStr("session.id", "bench-"+tid.String())
			}
		}
	}
}
