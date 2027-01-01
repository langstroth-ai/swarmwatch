package ingest_test

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// A client that sends headers and then trickles (or never sends) its body
// holds an in-flight slot. Without a read deadline, MaxInFlight such
// clients lock every exporter out with 503s forever (slowloris).
func TestSlowBodyReleasesSlot(t *testing.T) {
	_, httpURL := startWith(t, ingest.Config{MaxInFlight: 1, ReadTimeout: 200 * time.Millisecond}, &countSink{})
	host := strings.TrimPrefix(httpURL, "http://")
	c, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "POST /v1/traces HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-protobuf\r\nContent-Length: 1000\r\n\r\nab")
	time.Sleep(50 * time.Millisecond) // the stalled request holds the slot
	deadline := time.Now().Add(3 * time.Second)
	for {
		if r := post(t, httpURL+"/v1/traces", oneSpan(true)); r.StatusCode == http.StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("slot still held by a stalled body after 3s")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
