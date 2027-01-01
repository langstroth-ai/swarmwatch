package ingest_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

type capture struct {
	td []ptrace.Traces
	md []pmetric.Metrics
	ld []plog.Logs
}

func (c *capture) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	c.td = append(c.td, td)
	return nil
}
func (c *capture) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	c.md = append(c.md, md)
	return nil
}
func (c *capture) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	c.ld = append(c.ld, ld)
	return nil
}

var t0 = time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)

func payloads() (ptrace.Traces, pmetric.Metrics, plog.Logs) {
	td := ptrace.NewTraces()
	sp := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetStartTimestamp(pcommon.NewTimestampFromTime(t0))
	sp.SetEndTimestamp(pcommon.NewTimestampFromTime(t0.Add(time.Minute)))
	sp.Events().AppendEmpty().SetTimestamp(pcommon.NewTimestampFromTime(t0.Add(time.Second)))

	md := pmetric.NewMetrics()
	m := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	dp := m.SetEmptySum().DataPoints().AppendEmpty()
	dp.SetStartTimestamp(pcommon.NewTimestampFromTime(t0))
	dp.SetTimestamp(pcommon.NewTimestampFromTime(t0.Add(2 * time.Minute)))
	h := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().AppendEmpty().SetEmptyHistogram().DataPoints().AppendEmpty()
	h.SetTimestamp(pcommon.NewTimestampFromTime(t0.Add(3 * time.Minute)))

	ld := plog.NewLogs()
	lr := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr.SetTimestamp(pcommon.NewTimestampFromTime(t0))
	lr.Attributes().PutStr("event.timestamp", "2026-01-10T09:00:00.000Z")
	// ObservedTimestamp left unset: it must stay unset.
	return td, md, ld
}

func TestShiftMovesEveryTimestamp(t *testing.T) {
	ctx := context.Background()
	var c capture
	by := 300 * 24 * time.Hour
	s := ingest.Shift{Sink: &c, By: by}
	td, md, ld := payloads()
	if err := s.ConsumeTraces(ctx, td); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumeMetrics(ctx, md); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumeLogs(ctx, ld); err != nil {
		t.Fatal(err)
	}
	want := func(name string, got pcommon.Timestamp, at time.Time) {
		t.Helper()
		if !got.AsTime().Equal(at.Add(by)) {
			t.Errorf("%s = %v, want %v", name, got.AsTime(), at.Add(by))
		}
	}
	sp := c.td[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	want("span start", sp.StartTimestamp(), t0)
	want("span end", sp.EndTimestamp(), t0.Add(time.Minute))
	want("span event", sp.Events().At(0).Timestamp(), t0.Add(time.Second))
	ms := c.md[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	want("sum start", ms.At(0).Sum().DataPoints().At(0).StartTimestamp(), t0)
	want("sum time", ms.At(0).Sum().DataPoints().At(0).Timestamp(), t0.Add(2*time.Minute))
	want("histogram time", ms.At(1).Histogram().DataPoints().At(0).Timestamp(), t0.Add(3*time.Minute))
	lr := c.ld[0].ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	want("log time", lr.Timestamp(), t0)
	if lr.ObservedTimestamp() != 0 {
		t.Errorf("unset observed time became %v", lr.ObservedTimestamp().AsTime())
	}
	if v, _ := lr.Attributes().Get("event.timestamp"); v.Str() != t0.Add(by).Format("2006-01-02T15:04:05.000Z") {
		t.Errorf("event.timestamp = %s", v.Str())
	}
}

func TestLatestTime(t *testing.T) {
	ctx := context.Background()
	f := filepath.Join(t.TempDir(), "x.jsonl")
	out, err := os.Create(f)
	if err != nil {
		t.Fatal(err)
	}
	rec := ingest.NewRecorder(out)
	td, md, ld := payloads()
	_ = rec.ConsumeTraces(ctx, td)
	_ = rec.ConsumeMetrics(ctx, md)
	_ = rec.ConsumeLogs(ctx, ld)
	out.Close()
	got, err := ingest.LatestTime(ctx, f)
	if err != nil || !got.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("LatestTime = %v, %v; want %v", got, err, t0.Add(3*time.Minute))
	}
}
