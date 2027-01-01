package ingest_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// Off loopback, ingest without a token lets anyone on the network forge
// cost, usage, host liveness and run graphs. TLS (or -otlp-insecure) only
// protects the wire, so Start refuses a non-loopback listener with no
// token unless the operator opts out explicitly.
func TestTokenRequiredOffLoopback(t *testing.T) {
	r := ingest.New(ingest.Config{HTTPAddr: "0.0.0.0:0", AllowInsecure: true}, &countSink{}, nil)
	if err := r.Start(); !errors.Is(err, ingest.ErrNoToken) {
		r.Shutdown(context.Background())
		t.Fatalf("no token on 0.0.0.0: %v, want ErrNoToken", err)
	}
	for _, cfg := range []ingest.Config{
		{HTTPAddr: "0.0.0.0:0", AllowInsecure: true, Token: "t"},
		{HTTPAddr: "0.0.0.0:0", AllowInsecure: true, AllowNoToken: true},
		{HTTPAddr: "127.0.0.1:0"},
	} {
		r := ingest.New(cfg, &countSink{}, nil)
		if err := r.Start(); err != nil {
			t.Errorf("%+v: %v", cfg, err)
		}
		r.Shutdown(context.Background())
	}
}

// rawCodec sends its []byte argument unchanged, so a test can put any bytes
// on the wire as a gRPC request message.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error)   { return v.([]byte), nil }
func (rawCodec) Unmarshal(b []byte, v any) error { return nil }
func (rawCodec) Name() string                    { return "proto" }

// An unauthenticated gRPC client must be rejected before its message is
// buffered and decoded: otherwise every stream costs up to the message
// limit of memory and a full protobuf decode for free. A malformed body
// shows the order: the answer must be Unauthenticated, not a decode error.
func TestGRPCAuthBeforeDecode(t *testing.T) {
	grpcAddr, _ := startWith(t, ingest.Config{Token: "s3cret"}, &countSink{})
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	garbage := bytes.Repeat([]byte{0xff}, 1<<20)
	var out []byte
	err = conn.Invoke(context.Background(), "/opentelemetry.proto.collector.trace.v1.TraceService/Export",
		garbage, &out, grpc.ForceCodec(rawCodec{}))
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauthenticated garbage: %v, want Unauthenticated", err)
	}
}

// Per-source tokens: each sender's own token is accepted, a revoked (absent)
// one and a missing header are not, and Tokens alone count as auth for the
// non-loopback refusal.
func TestPerSourceTokens(t *testing.T) {
	_, httpURL := startWith(t, ingest.Config{Tokens: map[string]string{"ligus-ws-acme": "a-tok", "ci": "c-tok"}}, &countSink{})
	for _, tc := range []struct {
		auth string
		want int
	}{
		{"Bearer a-tok", http.StatusOK},
		{"Bearer c-tok", http.StatusOK},
		{"Bearer old-tok", http.StatusUnauthorized},
		{"", http.StatusUnauthorized},
	} {
		req, _ := http.NewRequest(http.MethodPost, httpURL+"/v1/logs", bytes.NewReader(nil))
		req.Header.Set("Content-Type", "application/x-protobuf")
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("auth %q: %d, want %d", tc.auth, resp.StatusCode, tc.want)
		}
	}
	r := ingest.New(ingest.Config{HTTPAddr: "0.0.0.0:0", AllowInsecure: true, Tokens: map[string]string{"a": "t"}}, &countSink{}, nil)
	if err := r.Start(); err != nil {
		t.Errorf("per-source tokens on 0.0.0.0: %v", err)
	}
	r.Shutdown(context.Background())
	r = ingest.New(ingest.Config{HTTPAddr: "0.0.0.0:0", AllowInsecure: true, Tokens: map[string]string{"a": ""}}, &countSink{}, nil)
	if err := r.Start(); !errors.Is(err, ingest.ErrNoToken) {
		r.Shutdown(context.Background())
		t.Errorf("only empty tokens on 0.0.0.0: %v, want ErrNoToken", err)
	}
}
