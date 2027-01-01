package ingest_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// A web page the user visits can POST to the loopback OTLP/HTTP port with a
// CORS-safelisted Content-Type (text/plain, form encodings): the browser
// sends it without a preflight and the page never needs to read the answer.
// With the default loopback bind and no token, such a request must not be
// decoded as protobuf and stored: only the OTLP media types are accepted,
// and those force a preflight the receiver never approves.
func TestHTTPRefusesBrowserSimpleContentTypes(t *testing.T) {
	sink := &countSink{}
	_, httpURL := startWith(t, ingest.Config{}, sink)
	for _, ct := range []string{"text/plain", "text/plain;charset=UTF-8", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x", ""} {
		req, _ := http.NewRequest(http.MethodPost, httpURL+"/v1/traces", bytes.NewReader(oneSpan(true)))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Origin", "https://attacker.example")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Errorf("Content-Type %q: status %d, want 415", ct, resp.StatusCode)
		}
	}
	if sink.spans != 0 {
		t.Errorf("%d spans from browser-simple requests reached the sink", sink.spans)
	}
	// The OTLP media types still work, with parameters and any case.
	for _, ct := range []string{"application/x-protobuf", "application/protobuf", "Application/X-Protobuf; charset=binary"} {
		resp, err := http.Post(httpURL+"/v1/traces", ct, bytes.NewReader(oneSpan(true)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Content-Type %q: status %d, want 200", ct, resp.StatusCode)
		}
	}
	resp, err := http.Post(httpURL+"/v1/traces", "application/json; charset=utf-8", bytes.NewReader([]byte(`{"resourceSpans":[]}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("JSON: status %d, want 200", resp.StatusCode)
	}
}
