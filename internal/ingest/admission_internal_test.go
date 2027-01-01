package ingest

import (
	"bytes"
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

type countingListener struct {
	net.Listener
	read *atomic.Int64
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return countingConn{Conn: c, read: l.read}, nil
}

type countingConn struct {
	net.Conn
	read *atomic.Int64
}

func (c countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

type holdSink struct {
	entered chan struct{}
	release chan struct{}
}

func (h holdSink) wait() error                                           { h.entered <- struct{}{}; <-h.release; return nil }
func (h holdSink) ConsumeTraces(context.Context, ptrace.Traces) error    { return h.wait() }
func (h holdSink) ConsumeMetrics(context.Context, pmetric.Metrics) error { return h.wait() }
func (h holdSink) ConsumeLogs(context.Context, plog.Logs) error          { return h.wait() }

type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error)   { return v.([]byte), nil }
func (rawCodec) Unmarshal(b []byte, v any) error { return nil }
func (rawCodec) Name() string                    { return "proto" }

// Memory under bursts is bounded by in-flight slots × message size only if
// a gRPC request is turned away before its message is read. Slots were
// taken after the read, so every extra connection could make the server
// buffer a full message just to refuse it.
func TestGRPCRefusedBeforeMessageIsRead(t *testing.T) {
	sink := holdSink{entered: make(chan struct{}, 2), release: make(chan struct{})}
	defer close(sink.release)
	var read atomic.Int64
	r := New(Config{GRPCAddr: "127.0.0.1:0", MaxInFlight: 1}, sink, nil)
	r.wrapListener = func(l net.Listener) net.Listener { return countingListener{Listener: l, read: &read} }
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Shutdown(context.Background())
	addr := r.Addrs()[0][len("grpc://"):]
	const method = "/opentelemetry.proto.collector.trace.v1.TraceService/Export"

	// Occupy the only slot.
	a, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	td := ptrace.NewTraces()
	sp := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{1})
	sp.SetSpanID(pcommon.SpanID{1})
	one, _ := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	go func() {
		var out []byte
		_ = a.Invoke(context.Background(), method, one, &out, grpc.ForceCodec(rawCodec{}))
	}()
	<-sink.entered

	b, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	before := read.Load()
	big := bytes.Repeat([]byte{0x0a}, 8<<20)
	var out []byte
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = b.Invoke(ctx, method, big, &out, grpc.ForceCodec(rawCodec{}))
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("over the in-flight limit: %v, want Unavailable", err)
	}
	if n := read.Load() - before; n > 1<<20 {
		t.Fatalf("server read %d bytes of a refused 8 MiB request", n)
	}
	// The slot comes back when the held RPC ends.
	sink.release <- struct{}{}
}
