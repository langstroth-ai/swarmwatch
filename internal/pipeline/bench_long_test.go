package pipeline_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// BenchmarkLongSession streams one long session in small batches (a turn of
// four spans each). Synchronous assembly re-reads the whole session per
// batch, so cost grows with session length; debounced assembly (serve's
// mode) reassembles once per tick — modelled here as one flush per 100
// batches. Compare spans/s of the two sub-benchmarks.
func BenchmarkLongSession(b *testing.B) {
	for _, mode := range []struct {
		name     string
		debounce time.Duration
	}{{"sync", 0}, {"debounced", time.Hour}} {
		b.Run(mode.name, func(b *testing.B) {
			ctx := context.Background()
			p, _ := newPipelineAt(b, b.TempDir()+"/bench.db")
			p.Debounce = mode.debounce
			spans := 0
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				batch := turnBatch(i)
				spans += len(batch.Spans)
				if err := p.Write(ctx, batch); err != nil {
					b.Fatal(err)
				}
				if mode.debounce > 0 && i%100 == 99 {
					if err := p.Flush(ctx); err != nil {
						b.Fatal(err)
					}
				}
			}
			if err := p.Flush(ctx); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(spans)/b.Elapsed().Seconds(), "spans/s")
		})
	}
}

func turnBatch(i int) model.Batch {
	t := time.Unix(1_700_000_000, 0).Add(time.Duration(i) * time.Second)
	tr := fmt.Sprintf("trace-%08d", i)
	sp := func(id, parent string, kind model.Kind) model.Span {
		return model.Span{TraceID: tr, SpanID: tr + id, ParentSpanID: parent, Name: string(kind), Kind: kind, Runtime: "bench",
			SessionID: "long", Start: t, End: t.Add(500 * time.Millisecond),
			Usage: model.Usage{InputTokens: 10, OutputTokens: 5, Reported: kind == model.KindChat}}
	}
	root := sp("a", "", model.KindInvokeAgent)
	return model.Batch{Spans: []model.Span{root, sp("c1", root.SpanID, model.KindChat), sp("t", root.SpanID, model.KindExecuteTool),
		sp("c2", root.SpanID, model.KindChat)}}
}
