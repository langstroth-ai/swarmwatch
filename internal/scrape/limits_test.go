package scrape_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/scrape"
)

// A scrape target is operator-named, but what it returns is not trusted:
// an endless body must not exhaust memory, a redirect must not send the
// scraper to another host (internal services), and a password in the
// target URL must not reach the logs.
func TestScrapeBodyLimitAndRedirects(t *testing.T) {
	huge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pad := strings.Repeat("x", 1000)
		for i := 0; i < (scrape.MaxBodyBytes>>10)+64; i++ {
			if _, err := fmt.Fprintf(w, "big{i=\"%d\",p=\"%s\"} 1\n", i, pad); err != nil {
				return
			}
		}
	}))
	defer huge.Close()
	s := &scrape.Scraper{}
	if _, err := s.Once(context.Background(), scrape.Target{Name: "huge", URL: huge.URL + "/metrics", Profile: "generic"}); err == nil {
		t.Error("oversized body accepted")
	}

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("internal_secret 1\n"))
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/metrics", http.StatusFound)
	}))
	defer redir.Close()
	if pts, err := s.Once(context.Background(), scrape.Target{Name: "r", URL: redir.URL + "/metrics", Profile: "generic"}); err == nil {
		t.Errorf("cross-host redirect followed: %d points", len(pts))
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer down.Close()
	u := strings.Replace(down.URL, "http://", "http://user:hunter2@", 1) + "/metrics"
	if _, err := s.Once(context.Background(), scrape.Target{Name: "d", URL: u, Profile: "generic"}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error leaks the URL password: %v", err)
	}
}
