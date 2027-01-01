// Command synthfixtures writes the synthetic OTLP fixtures under
// testdata/otlp: shapes taken from upstream documentation or the runtime's
// own code where no real capture exists yet (ADR 0002 prefers real
// captures; replace a synthetic file once one is available).
//
//	go run ./tools/synthfixtures -o testdata/otlp
//
// Output is deterministic: fixed ids and timestamps.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

var base = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func ts(ms int) pcommon.Timestamp {
	return pcommon.NewTimestampFromTime(base.Add(time.Duration(ms) * time.Millisecond))
}

func traceID(n byte) pcommon.TraceID {
	return pcommon.TraceID{0x5f, 0x1c, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, n}
}
func spanID(n byte) pcommon.SpanID { return pcommon.SpanID{0x3a, 0, 0, 0, 0, 0, 0, n} }

// put sets attributes from alternating key/value pairs; values may be
// string, int, float64 or bool.
func put(m pcommon.Map, kv ...any) {
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i].(string)
		switch v := kv[i+1].(type) {
		case string:
			m.PutStr(k, v)
		case int:
			m.PutInt(k, int64(v))
		case float64:
			m.PutDouble(k, v)
		case bool:
			m.PutBool(k, v)
		case []string:
			s := m.PutEmptySlice(k)
			for _, x := range v {
				s.AppendEmpty().SetStr(x)
			}
		default:
			panic(fmt.Sprintf("attr %s: unsupported %T", k, v))
		}
	}
}

type spanSpec struct {
	id, parent byte
	name       string
	start, end int
	errStatus  bool
	attrs      []any
	events     []eventSpec
}

type eventSpec struct {
	name  string
	at    int
	attrs []any
}

func addSpans(ss ptrace.ScopeSpans, trace byte, specs ...spanSpec) {
	for _, s := range specs {
		sp := ss.Spans().AppendEmpty()
		sp.SetTraceID(traceID(trace))
		sp.SetSpanID(spanID(s.id))
		if s.parent != 0 {
			sp.SetParentSpanID(spanID(s.parent))
		}
		sp.SetName(s.name)
		sp.SetStartTimestamp(ts(s.start))
		sp.SetEndTimestamp(ts(s.end))
		if s.errStatus {
			sp.Status().SetCode(ptrace.StatusCodeError)
		}
		put(sp.Attributes(), s.attrs...)
		for _, e := range s.events {
			ev := sp.Events().AppendEmpty()
			ev.SetName(e.name)
			ev.SetTimestamp(ts(e.at))
			put(ev.Attributes(), e.attrs...)
		}
	}
}

type logSpec struct {
	name  string // body (Claude Code puts the event name there)
	at    int
	trace byte
	span  byte
	attrs []any
}

func addLogs(sl plog.ScopeLogs, specs ...logSpec) {
	for _, s := range specs {
		lr := sl.LogRecords().AppendEmpty()
		lr.SetTimestamp(ts(s.at))
		lr.SetObservedTimestamp(ts(s.at))
		lr.Body().SetStr(s.name)
		if s.trace != 0 {
			lr.SetTraceID(traceID(s.trace))
			lr.SetSpanID(spanID(s.span))
		}
		put(lr.Attributes(), s.attrs...)
	}
}

type fixture struct {
	name   string
	traces []ptrace.Traces
	logs   []plog.Logs
	metric []pmetric.Metrics
}

func (f fixture) write(dir string) error {
	out, err := os.Create(filepath.Join(dir, f.name))
	if err != nil {
		return err
	}
	defer out.Close()
	rec := ingest.NewRecorder(out)
	ctx := context.Background()
	for _, ld := range f.logs {
		if err := rec.ConsumeLogs(ctx, ld); err != nil {
			return err
		}
	}
	for _, td := range f.traces {
		if err := rec.ConsumeTraces(ctx, td); err != nil {
			return err
		}
	}
	for _, md := range f.metric {
		if err := rec.ConsumeMetrics(ctx, md); err != nil {
			return err
		}
	}
	return out.Close()
}

func main() {
	dir := flag.String("o", "testdata/otlp", "output directory")
	flag.Parse()
	for _, f := range []fixture{claudeRefusal(), copilotErrors(), geminiSession(), bedrockAccount()} {
		if err := f.write(*dir); err != nil {
			fmt.Fprintln(os.Stderr, "synthfixtures:", f.name+":", err)
			os.Exit(1)
		}
		fmt.Println("wrote", filepath.Join(*dir, f.name))
	}
}

func msDur(ms int) time.Duration { return time.Duration(ms) * time.Millisecond }
