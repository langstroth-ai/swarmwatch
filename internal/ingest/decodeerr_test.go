package ingest_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// A payload that does not decode is refused with a generic message: the
// decoder's error quotes the bytes around the fault, which can be a prompt
// or a token, and must not be echoed to the client (or logged).
func TestDecodeErrorsDoNotEchoThePayload(t *testing.T) {
	_, url := startWith(t, ingest.Config{}, &countSink{})
	const secret = "please-refactor-decodesentinel"
	for ct, body := range map[string]string{
		"application/json":       `{"resourceSpans":[{"resource":{"attributes":[{"key":"prompt","value":{"stringValue":"` + secret + `"}}]}},]` + secret,
		"application/x-protobuf": "\x0a\xff\xff\xff\x0f" + secret,
	} {
		resp, err := http.Post(url+"/v1/traces", ct, bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || strings.Contains(string(b), "sentinel") {
			t.Errorf("%s: %d %q", ct, resp.StatusCode, b)
		}
	}
}
