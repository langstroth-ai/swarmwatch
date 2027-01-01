package scrape_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/scrape"
)

// Scrape errors (logged by serve) never carry a target URL's credentials:
// userinfo or a query string where a gateway takes its key.
func TestScrapeErrorsRedactTargetURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer srv.Close()
	u := strings.Replace(srv.URL, "http://", "http://scrapeuser:scrapepass@", 1) + "/metrics?key=scrapekey"
	s := &scrape.Scraper{}
	_, err := s.Once(context.Background(), scrape.Target{Name: "gw", URL: u})
	if err == nil {
		t.Fatal("no error")
	}
	for _, secret := range []string{"scrapepass", "scrapekey", "scrapeuser"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks %s: %v", secret, err)
		}
	}
	_, err = s.Once(context.Background(), scrape.Target{Name: "gw", URL: "http://scrapeuser:scrapepass@127.0.0.1:1/metrics?key=scrapekey"})
	if err == nil || strings.Contains(err.Error(), "scrapepass") || strings.Contains(err.Error(), "scrapekey") {
		t.Errorf("connection error leaks the URL: %v", err)
	}
	if got := scrape.RedactURL("https://u:p@gpu-desk:8000/metrics?token=x"); got != "https://xxxxx@gpu-desk:8000/metrics?xxxxx" {
		t.Errorf("RedactURL = %q", got)
	}
}
