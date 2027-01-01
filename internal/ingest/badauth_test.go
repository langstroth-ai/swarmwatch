package ingest_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// Guessing ingest tokens is slowed down: after 20 wrong tokens a client is
// refused (HTTP 429, gRPC RESOURCE_EXHAUSTED) before its token is compared.
func TestWrongIngestTokensAreRateLimited(t *testing.T) {
	const tok = "ingest-token-0123456789abcdef0123"
	grpcAddr, url := startWith(t, ingest.Config{Token: tok}, &countSink{})
	for i := range 20 {
		if got := postWithToken(t, url+"/v1/traces", "wrong-token-0123456789abcdef0123456", oneSpan(true)); got != http.StatusUnauthorized {
			t.Fatalf("wrong token %d: %d", i, got)
		}
	}
	if got := postWithToken(t, url+"/v1/traces", tok, oneSpan(true)); got != http.StatusTooManyRequests {
		t.Errorf("HTTP after 20 failures: %d, want 429", got)
	}
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := ptraceotlp.NewExportRequest()
	if err := req.UnmarshalProto(oneSpan(true)); err != nil {
		t.Fatal(err)
	}
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+tok)
	if _, err := ptraceotlp.NewGRPCClient(conn).Export(ctx, req); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("gRPC from the same client after 20 failures: %v, want ResourceExhausted", err)
	}
}

func postWithToken(t *testing.T, url, token string, body []byte) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}
