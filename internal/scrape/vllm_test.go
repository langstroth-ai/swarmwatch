package scrape_test

import (
	"os"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func vllmSnap(t *testing.T, file string, at time.Time) scrape.Snapshot {
	t.Helper()
	f, err := os.Open(testfixtures.Path("vllm", file))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pts, err := scrape.Parse(f, "vllm", "gpu-node", at)
	if err != nil {
		t.Fatal(err)
	}
	return scrape.SummedSnapshot(pts)
}

func TestVLLMHealthLifetime(t *testing.T) {
	h := scrape.VLLMHealthFrom(nil, vllmSnap(t, "metrics-synthetic-t0.prom", time.Unix(1000, 0)))
	checks := []struct {
		name      string
		got, want float64
	}{
		{"running (sum of engines)", h.Running, 5},
		{"waiting", h.Waiting, 4},
		{"kv usage (busiest engine)", h.KVCacheUsage, 0.6},
		{"preemptions", h.Preemptions, 2},
		{"prefix cache", h.PrefixCacheRatio, 100000.0 / 200000.0},
		{"spec acceptance", h.SpecAcceptance, 6000.0 / 10000.0},
		{"mean ttft ms", h.MeanTTFTMs, 37.5 * 1000 / 150},
		{"mean itl ms", h.MeanITLMs, 20},
		{"mean queue ms", h.MeanQueueMs, 200},
		{"prefill (no data)", h.MeanPrefillMs, -1},
		{"tok/s without window", h.GenTokPerSec, -1},
	}
	for _, c := range checks {
		if !near(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestVLLMHealthWindow(t *testing.T) {
	t0 := vllmSnap(t, "metrics-synthetic-t0.prom", time.Unix(1000, 0))
	t1 := vllmSnap(t, "metrics-synthetic-t1.prom", time.Unix(1010, 0))
	h := scrape.VLLMHealthFrom(&t0, t1)
	checks := []struct {
		name      string
		got, want float64
	}{
		{"waiting now", h.Waiting, 7},
		{"preemptions in window", h.Preemptions, 1},
		{"prompt tok/s", h.PromptTokPerSec, 2000},
		{"gen tok/s", h.GenTokPerSec, 300},
		{"prefix cache in window", h.PrefixCacheRatio, 0.75},
		{"spec acceptance in window", h.SpecAcceptance, 0.8},
		{"ttft in window", h.MeanTTFTMs, 500},
	}
	for _, c := range checks {
		if !near(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	// A restart (counters below the previous scrape) falls back to lifetime.
	if h := scrape.VLLMHealthFrom(&t1, t0); !near(h.SpecAcceptance, 0.6) {
		t.Errorf("after reset acceptance = %v, want lifetime 0.6", h.SpecAcceptance)
	}
}
