package ingest_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// While the data volume is nearly full, ingest is refused with the codes
// OTLP exporters retry (they keep the data), instead of accepting requests
// whose writes then fail. It resumes when space returns.
func TestAdmitRefusesRetryably(t *testing.T) {
	var full atomic.Bool
	full.Store(true)
	sink := &countSink{}
	grpcAddr, httpURL := startWith(t, ingest.Config{Admit: func() error {
		if full.Load() {
			return errors.New("disk space low")
		}
		return nil
	}}, sink)
	resp := post(t, httpURL+"/v1/traces", oneSpan(true))
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("http while full: %d %v", resp.StatusCode, resp.Header)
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
	_, err = ptraceotlp.NewGRPCClient(conn).Export(context.Background(), req)
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("grpc while full: %v", err)
	}
	full.Store(false)
	if resp := post(t, httpURL+"/v1/traces", oneSpan(true)); resp.StatusCode != http.StatusOK {
		t.Fatalf("http after recovery: %d", resp.StatusCode)
	}
	if _, err := ptraceotlp.NewGRPCClient(conn).Export(context.Background(), req); err != nil {
		t.Fatalf("grpc after recovery: %v", err)
	}
}
