package ingest

import (
	"context"
	"os"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// Shift is a Sink that moves every timestamp of a payload by By before
// passing it on: replay -shift-to-now and the demo use it to re-anchor
// recorded or generated telemetry to the present, so views keyed to "now"
// (the last 24 hours, the last 7 days) show it and retention keeps it.
//
// It moves span start/end and span-event times, log record and observed
// times, metric data-point start and sample times, exemplars, and the
// RFC 3339 event.timestamp attribute some runtimes copy onto log records.
// Zero timestamps stay zero (unset).
type Shift struct {
	Sink Sink
	By   time.Duration
}

// ConsumeTraces implements Sink.
func (s Shift) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	if s.By != 0 {
		walkTraces(td, s.move)
		walkTraceAttrs(td, s.moveAttrs)
	}
	return s.Sink.ConsumeTraces(ctx, td)
}

// ConsumeMetrics implements Sink.
func (s Shift) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	if s.By != 0 {
		walkMetrics(md, s.move)
	}
	return s.Sink.ConsumeMetrics(ctx, md)
}

// ConsumeLogs implements Sink.
func (s Shift) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	if s.By != 0 {
		walkLogs(ld, s.move)
		walkLogAttrs(ld, s.moveAttrs)
	}
	return s.Sink.ConsumeLogs(ctx, ld)
}

func (s Shift) move(t pcommon.Timestamp) pcommon.Timestamp {
	if t == 0 {
		return 0
	}
	return pcommon.NewTimestampFromTime(t.AsTime().Add(s.By))
}

// moveAttrs shifts the RFC 3339 event.timestamp attribute.
func (s Shift) moveAttrs(m pcommon.Map) {
	v, ok := m.Get("event.timestamp")
	if !ok || v.Type() != pcommon.ValueTypeStr {
		return
	}
	t, err := time.Parse(time.RFC3339Nano, v.Str())
	if err != nil {
		return
	}
	v.SetStr(t.Add(s.By).UTC().Format("2006-01-02T15:04:05.000Z"))
}

// tsFunc maps one timestamp; walk* apply it to every timestamp field.
type tsFunc func(pcommon.Timestamp) pcommon.Timestamp

func walkTraces(td ptrace.Traces, f tsFunc) {
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		sss := rss.At(i).ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			sps := sss.At(j).Spans()
			for k := 0; k < sps.Len(); k++ {
				sp := sps.At(k)
				sp.SetStartTimestamp(f(sp.StartTimestamp()))
				sp.SetEndTimestamp(f(sp.EndTimestamp()))
				evs := sp.Events()
				for e := 0; e < evs.Len(); e++ {
					evs.At(e).SetTimestamp(f(evs.At(e).Timestamp()))
				}
			}
		}
	}
}

func walkTraceAttrs(td ptrace.Traces, f func(pcommon.Map)) {
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		sss := rss.At(i).ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			sps := sss.At(j).Spans()
			for k := 0; k < sps.Len(); k++ {
				f(sps.At(k).Attributes())
				evs := sps.At(k).Events()
				for e := 0; e < evs.Len(); e++ {
					f(evs.At(e).Attributes())
				}
			}
		}
	}
}

func walkLogs(ld plog.Logs, f tsFunc) {
	rls := ld.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		sls := rls.At(i).ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				lr := lrs.At(k)
				lr.SetTimestamp(f(lr.Timestamp()))
				lr.SetObservedTimestamp(f(lr.ObservedTimestamp()))
			}
		}
	}
}

func walkLogAttrs(ld plog.Logs, f func(pcommon.Map)) {
	rls := ld.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		sls := rls.At(i).ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				f(lrs.At(k).Attributes())
			}
		}
	}
}

func walkMetrics(md pmetric.Metrics, f tsFunc) {
	number := func(dps pmetric.NumberDataPointSlice) {
		for i := 0; i < dps.Len(); i++ {
			dp := dps.At(i)
			dp.SetStartTimestamp(f(dp.StartTimestamp()))
			dp.SetTimestamp(f(dp.Timestamp()))
			walkExemplars(dp.Exemplars(), f)
		}
	}
	rms := md.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				m := ms.At(k)
				switch m.Type() {
				case pmetric.MetricTypeGauge:
					number(m.Gauge().DataPoints())
				case pmetric.MetricTypeSum:
					number(m.Sum().DataPoints())
				case pmetric.MetricTypeHistogram:
					dps := m.Histogram().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						dp := dps.At(d)
						dp.SetStartTimestamp(f(dp.StartTimestamp()))
						dp.SetTimestamp(f(dp.Timestamp()))
						walkExemplars(dp.Exemplars(), f)
					}
				case pmetric.MetricTypeExponentialHistogram:
					dps := m.ExponentialHistogram().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						dp := dps.At(d)
						dp.SetStartTimestamp(f(dp.StartTimestamp()))
						dp.SetTimestamp(f(dp.Timestamp()))
						walkExemplars(dp.Exemplars(), f)
					}
				case pmetric.MetricTypeSummary:
					dps := m.Summary().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						dp := dps.At(d)
						dp.SetStartTimestamp(f(dp.StartTimestamp()))
						dp.SetTimestamp(f(dp.Timestamp()))
					}
				}
			}
		}
	}
}

func walkExemplars(es pmetric.ExemplarSlice, f tsFunc) {
	for i := 0; i < es.Len(); i++ {
		es.At(i).SetTimestamp(f(es.At(i).Timestamp()))
	}
}

// latest is a Sink that records the newest timestamp it sees.
type latest struct{ max pcommon.Timestamp }

func (l *latest) see(t pcommon.Timestamp) pcommon.Timestamp {
	if t > l.max {
		l.max = t
	}
	return t
}

func (l *latest) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	walkTraces(td, l.see)
	return nil
}

func (l *latest) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	walkMetrics(md, l.see)
	return nil
}

func (l *latest) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	walkLogs(ld, l.see)
	return nil
}

// LatestTime returns the newest timestamp in the fixture files (zero when
// they hold none). replay -shift-to-now shifts by now minus this, so the
// newest record lands at the present and the rest keep their spacing.
func LatestTime(ctx context.Context, paths ...string) (time.Time, error) {
	var l latest
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return time.Time{}, err
		}
		err = Replay(ctx, f, &l)
		f.Close()
		if err != nil {
			return time.Time{}, err
		}
	}
	if l.max == 0 {
		return time.Time{}, nil
	}
	return l.max.AsTime(), nil
}
