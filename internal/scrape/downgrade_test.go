package scrape_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/scrape"
)

// sniffConn replays the byte Accept peeked at.
type sniffConn struct {
	net.Conn
	r *bufio.Reader
}

func (c sniffConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// sniffListener serves TLS and plaintext HTTP on one port, telling them
// apart by the first byte (0x16 opens a TLS handshake).
type sniffListener struct {
	net.Listener
	cfg *tls.Config
}

func (l sniffListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	sc := sniffConn{c, bufio.NewReader(c)}
	if b, err := sc.r.Peek(1); err == nil && b[0] == 0x16 {
		return tls.Server(sc, l.cfg), nil
	}
	return sc, nil
}

// A target scraped over https must not be able to redirect the scraper to
// plain http, even on its own host and port: the response (and anything
// the redirect is steered through) would cross the network in clear text.
func TestScrapeRefusesHTTPSToHTTPRedirect(t *testing.T) {
	certSrv := httptest.NewTLSServer(http.NotFoundHandler())
	certSrv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			http.Redirect(w, r, "http://"+r.Host+"/metrics", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("downgraded_secret 1\n"))
	})}
	go func() { _ = srv.Serve(sniffListener{ln, certSrv.TLS}) }()
	t.Cleanup(func() { srv.Close() })

	s := &scrape.Scraper{Client: certSrv.Client()}
	target := "https://" + ln.Addr().String() + "/metrics"
	if pts, err := s.Once(context.Background(), scrape.Target{Name: "tls", URL: target, Profile: "generic"}); err == nil {
		t.Errorf("https -> http redirect followed: %d points", len(pts))
	}

	// The plaintext side is reachable, so the refusal is the policy, not a
	// broken server.
	resp, err := http.Get("http://" + ln.Addr().String() + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("plaintext side: %d", resp.StatusCode)
	}
}
