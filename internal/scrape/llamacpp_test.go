package scrape_test

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func load(t *testing.T, metrics, slots string) scrape.LlamaSnapshot {
	t.Helper()
	f, err := os.Open(testfixtures.Path("llamacpp", metrics))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pts, err := scrape.Parse(f, "llamacpp", "worker-a", time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	sf, err := os.Open(testfixtures.Path("llamacpp", slots))
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	sl, err := scrape.ParseSlots(sf)
	if err != nil {
		t.Fatal(err)
	}
	return scrape.SnapshotFromPoints(pts, sl)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// Real fixture from a worker with speculative decoding on.
func TestLlamaHealthLifetime(t *testing.T) {
	s := load(t, "metrics-spec-1slot.prom", "slots-1slot.json")
	h := scrape.Health(nil, s)
	if h.TotalSlots != 1 || h.BusySlots != 0 {
		t.Errorf("slots %d busy %d", h.TotalSlots, h.BusySlots)
	}
	if want := 116.0 / 1458.0; !near(h.SpecAcceptance, want) {
		t.Errorf("spec acceptance %.4f, want accepted/draft = %.4f", h.SpecAcceptance, want)
	}
	if want := 259974.0 / (259974.0 + 48072.0); !near(h.PrefixCacheRatio, want) {
		t.Errorf("prefix cache ratio %.4f, want %.4f", h.PrefixCacheRatio, want)
	}
	if want := 12206.0 / 138.076; !near(h.GenTokPerSec, want) {
		t.Errorf("gen tok/s %.2f, want %.2f", h.GenTokPerSec, want)
	}
	if want := 9451.0 / 32768.0; !near(h.ContextPressure, want) {
		t.Errorf("context pressure %.4f, want %.4f", h.ContextPressure, want)
	}
}

func TestLlamaHealthWindowAndReset(t *testing.T) {
	prev := load(t, "metrics-spec-1slot.prom", "slots-1slot.json")
	cur := load(t, "metrics-spec-1slot.prom", "slots-1slot.json")
	cur.Metrics["llamacpp:spec_decode_num_draft_tokens_total"] += 100
	cur.Metrics["llamacpp:spec_decode_num_accepted_tokens_total"] += 40
	if h := scrape.Health(&prev, cur); !near(h.SpecAcceptance, 0.4) {
		t.Errorf("window acceptance %.3f, want 0.4", h.SpecAcceptance)
	}
	// Server restart: counters go back to small values.
	reset := load(t, "metrics-4slot.prom", "slots-4slot.json")
	if h := scrape.Health(&prev, reset); h.SpecAcceptance != -1 || h.TotalSlots != 4 {
		t.Errorf("after reset: acceptance %.3f (want -1, no drafts), slots %d", h.SpecAcceptance, h.TotalSlots)
	}
}

func TestParseLabelsAndTypes(t *testing.T) {
	in := "# TYPE x_total counter\nx_total{position=\"1\"} 3\n# TYPE g gauge\ng 2.5\n"
	pts, err := scrape.Parse(strings.NewReader(in), "p", "e", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 2 {
		t.Fatalf("points %d", len(pts))
	}
	for _, p := range pts {
		if p.Labels["endpoint"] != "e" {
			t.Errorf("missing endpoint label: %+v", p)
		}
		if p.Name == "x_total" && (p.Temporality != "cumulative" || p.Labels["position"] != "1") {
			t.Errorf("counter: %+v", p)
		}
	}
}
