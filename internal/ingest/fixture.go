package ingest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// Fixture files are JSON Lines. Each line is one OTLP export request in the
// standard OTLP/JSON encoding, tagged with its signal:
//
//	{"signal":"logs","payload":{"resourceLogs":[...]}}
//
// This is the format `swarmwatch record` writes and `swarmwatch replay` and
// the tests read. Keeping the payload in OTLP/JSON means fixtures can also be
// replayed into any other OTLP backend with curl.

// FixtureLine is one line of a fixture file.
type FixtureLine struct {
	Signal  string          `json:"signal"` // traces | metrics | logs
	Payload json.RawMessage `json:"payload"`
}

// Recorder is a Sink that appends every payload to a fixture writer.
type Recorder struct {
	mu sync.Mutex
	w  io.Writer
	tm ptrace.JSONMarshaler
	mm pmetric.JSONMarshaler
	lm plog.JSONMarshaler
}

// NewRecorder returns a Recorder writing to w.
func NewRecorder(w io.Writer) *Recorder { return &Recorder{w: w} }

func (r *Recorder) write(signal string, payload []byte, err error) error {
	if err != nil {
		return err
	}
	line, err := json.Marshal(FixtureLine{Signal: signal, Payload: payload})
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err = r.w.Write(append(line, '\n'))
	return err
}

// ConsumeTraces implements Sink.
func (r *Recorder) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	b, err := r.tm.MarshalTraces(td)
	return r.write("traces", b, err)
}

// ConsumeMetrics implements Sink.
func (r *Recorder) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	b, err := r.mm.MarshalMetrics(md)
	return r.write("metrics", b, err)
}

// ConsumeLogs implements Sink.
func (r *Recorder) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	b, err := r.lm.MarshalLogs(ld)
	return r.write("logs", b, err)
}

// Replay reads a fixture stream and feeds every line to sink, in order.
func Replay(ctx context.Context, rd io.Reader, sink Sink) error {
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	var (
		tu ptrace.JSONUnmarshaler
		mu pmetric.JSONUnmarshaler
		lu plog.JSONUnmarshaler
	)
	n := 0
	for sc.Scan() {
		n++
		if len(sc.Bytes()) == 0 {
			continue
		}
		var fl FixtureLine
		if err := json.Unmarshal(sc.Bytes(), &fl); err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
		var err error
		switch fl.Signal {
		case "traces":
			var td ptrace.Traces
			if td, err = tu.UnmarshalTraces(fl.Payload); err == nil {
				err = sink.ConsumeTraces(ctx, td)
			}
		case "metrics":
			var md pmetric.Metrics
			if md, err = mu.UnmarshalMetrics(fl.Payload); err == nil {
				err = sink.ConsumeMetrics(ctx, md)
			}
		case "logs":
			var ld plog.Logs
			if ld, err = lu.UnmarshalLogs(fl.Payload); err == nil {
				err = sink.ConsumeLogs(ctx, ld)
			}
		default:
			err = fmt.Errorf("unknown signal %q", fl.Signal)
		}
		if err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
	}
	return sc.Err()
}

// ReplayFile is Replay over a file path.
func ReplayFile(ctx context.Context, path string, sink Sink) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return Replay(ctx, f, sink)
}

// Fanout sends every payload to each sink in order and joins the errors.
type Fanout []Sink

// ConsumeTraces implements Sink.
func (f Fanout) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	var errs []error
	for _, s := range f {
		errs = append(errs, s.ConsumeTraces(ctx, td))
	}
	return errors.Join(errs...)
}

// ConsumeMetrics implements Sink.
func (f Fanout) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	var errs []error
	for _, s := range f {
		errs = append(errs, s.ConsumeMetrics(ctx, md))
	}
	return errors.Join(errs...)
}

// ConsumeLogs implements Sink.
func (f Fanout) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	var errs []error
	for _, s := range f {
		errs = append(errs, s.ConsumeLogs(ctx, ld))
	}
	return errors.Join(errs...)
}
