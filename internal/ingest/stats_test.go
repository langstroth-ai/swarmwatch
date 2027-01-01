package ingest_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// Accepted and rejected requests are counted by signal and reason, for
// /metrics.
func TestStatsCountOutcomes(t *testing.T) {
	sink := &countSink{}
	low := false
	r := ingest.New(ingest.Config{HTTPAddr: "127.0.0.1:0", Token: "tok", MaxTraceBytes: 1 << 10,
		Admit: func() error {
			if low {
				return errors.New("disk space low")
			}
			return nil
		}}, sink, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Shutdown(t.Context()) })
	url := r.Addrs()[0]
	send := func(path, tok string, body []byte) int {
		req, _ := http.NewRequest(http.MethodPost, url+path, bytesReader(body))
		req.Header.Set("Content-Type", "application/x-protobuf")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	send("/v1/traces", "tok", oneSpan(true))
	send("/v1/traces", "bad", oneSpan(true))
	send("/v1/traces", "tok", make([]byte, 4<<10))
	send("/v1/logs", "tok", []byte{0xff, 0xff})
	low = true
	send("/v1/metrics", "tok", nil)
	s := r.Stats()
	if s.Accepted["traces"] != 1 {
		t.Errorf("accepted %v", s.Accepted)
	}
	for k, want := range map[[2]string]int64{
		{"traces", ingest.ReasonUnauthorized}: 1,
		{"traces", ingest.ReasonTooLarge}:     1,
		{"logs", ingest.ReasonInvalid}:        1,
		{"metrics", ingest.ReasonDiskLow}:     1,
	} {
		if s.Rejected[k] != want {
			t.Errorf("rejected %v = %d, want %d (all: %v)", k, s.Rejected[k], want, s.Rejected)
		}
	}
	if s.Limit != ingest.DefaultMaxInFlight || s.InFlight != 0 {
		t.Errorf("inflight %d/%d", s.InFlight, s.Limit)
	}
}
