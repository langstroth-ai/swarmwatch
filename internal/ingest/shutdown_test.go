package ingest_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// Shutdown lets in-flight requests finish (the sender gets its 200 and the
// data is stored) and refuses new ones.
func TestShutdownDrainsInFlight(t *testing.T) {
	sink := &blockSink{entered: make(chan struct{}, 4), release: make(chan struct{})}
	r := ingest.New(ingest.Config{HTTPAddr: "127.0.0.1:0"}, sink, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	url := r.Addrs()[0]
	got := make(chan int, 1)
	go func() {
		resp, err := http.Post(url+"/v1/traces", "application/x-protobuf", bytesReader(oneSpan(true)))
		if err != nil {
			got <- -1
			return
		}
		resp.Body.Close()
		got <- resp.StatusCode
	}()
	<-sink.entered
	done := make(chan struct{})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.Shutdown(ctx)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Shutdown returned with a request in flight")
	case <-time.After(200 * time.Millisecond):
	}
	close(sink.release)
	if code := <-got; code != http.StatusOK {
		t.Fatalf("in-flight request: %d, want 200", code)
	}
	<-done
	if resp, err := http.Post(url+"/v1/traces", "application/x-protobuf", bytesReader(oneSpan(true))); err == nil {
		resp.Body.Close()
		t.Fatal("new request accepted after Shutdown")
	}
}

// A stuck gRPC handler cannot hold shutdown past its deadline.
func TestShutdownDeadlineStopsGRPC(t *testing.T) {
	sink := &blockSink{entered: make(chan struct{}, 4), release: make(chan struct{})}
	defer close(sink.release)
	r := ingest.New(ingest.Config{GRPCAddr: "127.0.0.1:0"}, sink, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient(r.Addrs()[0][len("grpc://"):], grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := ptraceotlp.NewExportRequest()
	_ = req.UnmarshalProto(oneSpan(true))
	go func() { _, _ = ptraceotlp.NewGRPCClient(conn).Export(context.Background(), req) }()
	<-sink.entered
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	r.Shutdown(ctx)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Shutdown took %v past a 300ms deadline", d)
	}
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
