package scrape_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/scrape"
)

// A body just under MaxBodyBytes made of tiny series expands to over a
// million points, each with its own label map, written to the store on
// every interval: a compromised or broken target could exhaust memory and
// disk without ever tripping the body limit. Like Prometheus' sample_limit,
// a scrape with more than scrape.MaxSamples samples fails as a whole.
func TestScrapeSampleLimit(t *testing.T) {
	var body bytes.Buffer
	for i := 0; body.Len() < scrape.MaxBodyBytes-64; i++ {
		fmt.Fprintf(&body, "m{i=\"%d\"} 1\n", i)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body.Bytes())
	}))
	defer srv.Close()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	pts, err := (&scrape.Scraper{}).Once(context.Background(), scrape.Target{Name: "many", URL: srv.URL + "/metrics", Profile: "generic"})
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Errorf("%d points accepted from one scrape (%d MiB allocated), want an error over %d samples",
			len(pts), (after.TotalAlloc-before.TotalAlloc)>>20, scrape.MaxSamples)
	}

	// Leading blanks, which the text parser skips, do not hide a sample.
	var padded bytes.Buffer
	for i := 0; i <= scrape.MaxSamples; i++ {
		fmt.Fprintf(&padded, " \tm{i=\"%d\"} 1\n", i)
	}
	if _, err := scrape.Parse(&padded, "generic", "e", time.Now()); err == nil {
		t.Error("indented samples over the limit accepted")
	}

	// A normal-sized exposition still scrapes.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < 1000; i++ {
			fmt.Fprintf(w, "m{i=\"%d\"} 1\n", i)
		}
	}))
	defer ok.Close()
	if pts, err := (&scrape.Scraper{}).Once(context.Background(), scrape.Target{Name: "ok", URL: ok.URL + "/metrics", Profile: "generic"}); err != nil || len(pts) != 1000 {
		t.Errorf("normal scrape: %d points, %v", len(pts), err)
	}
}

// The llama.cpp /slots and Ollama /api/ps JSON bodies are bounded the same
// way: millions of tiny entries under MaxBodyBytes would each become a
// struct and three points.
func TestScrapeJSONEntryLimit(t *testing.T) {
	entries := func(prefix, suffix string) []byte {
		var b bytes.Buffer
		b.WriteString(prefix)
		for i := 0; b.Len() < scrape.MaxBodyBytes-64; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{}`)
		}
		b.WriteString(suffix)
		return b.Bytes()
	}
	slots, ps := entries(`[`, `]`), entries(`{"models":[`, `]}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slots":
			_, _ = w.Write(slots)
		case "/api/ps":
			_, _ = w.Write(ps)
		default:
			_, _ = w.Write([]byte("llamacpp:requests_processing 1\n"))
		}
	}))
	defer srv.Close()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	pts, _ := (&scrape.Scraper{}).Once(context.Background(), scrape.Target{Name: "l", URL: srv.URL + "/metrics", Profile: "llamacpp"})
	runtime.ReadMemStats(&after)
	if len(pts) > scrape.MaxSamples {
		t.Errorf("llamacpp /slots: %d points (%d MiB allocated), want at most %d", len(pts), (after.TotalAlloc-before.TotalAlloc)>>20, scrape.MaxSamples)
	}
	runtime.GC()
	runtime.ReadMemStats(&before)
	pts, err := (&scrape.Scraper{}).Once(context.Background(), scrape.Target{Name: "o", URL: srv.URL, Profile: "ollama"})
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Errorf("ollama /api/ps: %d points (%d MiB allocated) accepted, want an error", len(pts), (after.TotalAlloc-before.TotalAlloc)>>20)
	}
	if got, err := scrape.ParseSlots(bytes.NewReader([]byte(`[{"id":0},{"id":1}]`))); err != nil || len(got) != 2 {
		t.Errorf("ParseSlots normal: %v %v", got, err)
	}
	if got, err := scrape.ParseSlots(bytes.NewReader([]byte(`null`))); err != nil || len(got) != 0 {
		t.Errorf("ParseSlots null: %v %v", got, err)
	}
	if got, err := scrape.ParseOllamaPS(bytes.NewReader([]byte(`{"x":[1,{"a":2}],"models":[{"name":"a"}],"y":3}`))); err != nil || len(got) != 1 || got[0].Name != "a" {
		t.Errorf("ParseOllamaPS normal: %v %v", got, err)
	}
}
