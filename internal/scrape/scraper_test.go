package scrape_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// fakeServer serves fixture files by path; missing paths answer 501.
func fakeServer(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok {
			http.Error(w, "not implemented", http.StatusNotImplemented)
			return
		}
		b, err := os.ReadFile(testfixtures.Path(f))
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func byName(pts []model.MetricPoint) map[string][]model.MetricPoint {
	m := map[string][]model.MetricPoint{}
	for _, p := range pts {
		m[p.Name] = append(m[p.Name], p)
	}
	return m
}

func TestLlamaCppScrapesSlotsToo(t *testing.T) {
	srv := fakeServer(t, map[string]string{
		"/metrics": "llamacpp/metrics-4slot.prom",
		"/slots":   "llamacpp/slots-4slot.json",
	})
	s := &scrape.Scraper{}
	pts, err := s.Once(context.Background(), scrape.Target{Name: "w", URL: srv.URL + "/metrics", Profile: scrape.ProfileLlamaCpp})
	if err != nil {
		t.Fatal(err)
	}
	m := byName(pts)
	if len(m["llamacpp:requests_processing"]) != 1 {
		t.Error("metrics not parsed")
	}
	if got := m[scrape.LlamaSlotsTotal]; len(got) != 1 || got[0].Value != 4 {
		t.Errorf("slots_total = %+v", got)
	}
	if got := m[scrape.LlamaSlotCtx]; len(got) != 4 || got[0].Labels["slot"] == "" || got[0].Labels["endpoint"] != "w" {
		t.Errorf("per-slot points = %+v", got)
	}
	if len(m[scrape.LlamaContextPressure]) != 1 {
		t.Error("no context pressure point")
	}
}

// --no-slots servers answer 501: the metrics scrape still succeeds.
func TestLlamaCppWithoutSlots(t *testing.T) {
	srv := fakeServer(t, map[string]string{"/metrics": "llamacpp/metrics-4slot.prom"})
	s := &scrape.Scraper{}
	pts, err := s.Once(context.Background(), scrape.Target{Name: "w", URL: srv.URL + "/metrics", Profile: scrape.ProfileLlamaCpp})
	if err != nil || len(pts) == 0 {
		t.Fatalf("pts %d, err %v", len(pts), err)
	}
	if len(byName(pts)[scrape.LlamaSlotsTotal]) != 0 {
		t.Error("slot points without /slots")
	}
}

func TestOllamaPoller(t *testing.T) {
	srv := fakeServer(t, map[string]string{"/api/ps": "ollama/ps-synthetic.json"})
	s := &scrape.Scraper{}
	pts, err := s.Once(context.Background(), scrape.Target{Name: "lab", URL: srv.URL, Profile: scrape.ProfileOllama})
	if err != nil {
		t.Fatal(err)
	}
	m := byName(pts)
	if got := m[scrape.OllamaModelsLoaded]; len(got) != 1 || got[0].Value != 2 {
		t.Errorf("models_loaded = %+v", got)
	}
	if got := m[scrape.OllamaVRAMBytes]; len(got) != 1 || got[0].Value != 10737418240+3221225472 {
		t.Errorf("vram = %+v", got)
	}
	if got := m[scrape.OllamaModelVRAM]; len(got) != 2 || got[0].Labels["model"] != "qwen3:14b" {
		t.Errorf("per model = %+v", got)
	}
	f, _ := os.Open(testfixtures.Path("ollama", "ps-synthetic.json"))
	defer f.Close()
	models, err := scrape.ParseOllamaPS(f)
	if err != nil {
		t.Fatal(err)
	}
	h := scrape.OllamaHealthFrom(models)
	if h.LoadedModels != 2 || !h.CPUOffload || len(h.Models) != 2 {
		t.Errorf("health = %+v (llama3.2 is partly on CPU)", h)
	}
}

type recWriter struct {
	mu sync.Mutex
	b  []model.Batch
}

func (w *recWriter) Write(_ context.Context, b model.Batch) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.b = append(w.b, b)
	return nil
}

func (w *recWriter) ups() map[string]float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]float64{}
	for _, b := range w.b {
		for _, p := range b.Metrics {
			if p.Name == "up" {
				out[p.Labels["endpoint"]] = p.Value
			}
		}
	}
	return out
}

// Each target runs its own loop: a dead target is up=0, the live one up=1.
func TestRunPerTargetAndUp(t *testing.T) {
	srv := fakeServer(t, map[string]string{"/metrics": "vllm/metrics-synthetic-t0.prom"})
	w := &recWriter{}
	ctx, cancel := context.WithCancel(context.Background())
	s := &scrape.Scraper{Out: w, Interval: time.Hour, Client: &http.Client{Timeout: time.Second}, Targets: []scrape.Target{
		{Name: "vllm", URL: srv.URL + "/metrics", Profile: scrape.ProfileVLLM},
		{Name: "dead", URL: "http://127.0.0.1:1/metrics"},
	}}
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(w.ups()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if ups := w.ups(); ups["vllm"] != 1 || ups["dead"] != 0 {
		t.Errorf("up = %v", ups)
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	os.WriteFile(good, []byte(`{"interval":"10s","targets":[
		{"name":"gpu","url":"http://gpu:8080/metrics","profile":"llamacpp","slots":false},
		{"name":"v","url":"https://v:8000/metrics","profile":"vllm","interval":"5s"},
		{"name":"node","url":"http://localhost:9100/metrics"}]}`), 0o600)
	c, err := scrape.LoadConfig(good)
	if err != nil {
		t.Fatal(err)
	}
	ts := c.ScrapeTargets()
	if time.Duration(c.Interval) != 10*time.Second || len(ts) != 3 {
		t.Fatalf("config = %+v", c)
	}
	if !ts[0].NoSlots || ts[1].Interval != 5*time.Second || ts[2].Profile != scrape.ProfileGeneric {
		t.Errorf("targets = %+v", ts)
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"targets":[{"name":"a","url":"ftp://x"},{"name":"a","url":"http://x","profile":"tgi"},{"url":"http://y"}]}`), 0o600)
	_, err = scrape.LoadConfig(bad)
	for _, want := range []string{"not an http(s) URL", "duplicate name", "unknown profile", "name is required"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v lacks %q", err, want)
		}
	}
	short := filepath.Join(dir, "short.json")
	os.WriteFile(short, []byte(`{"interval":"10ms","targets":[]}`), 0o600)
	if _, err := scrape.LoadConfig(short); err == nil {
		t.Error("sub-second interval accepted")
	}
}
