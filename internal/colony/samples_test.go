package colony_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
)

// Every sample a view emits names a catalog family with the right label
// count (the builder drops anything else silently), and /metrics renders
// them.
func TestSamplesMatchCatalog(t *testing.T) {
	ctx := context.Background()
	empty := newService(t, newStore(t), at(0))
	if _, err := empty.Samples(ctx, at(0)); err != nil {
		t.Fatalf("empty store: %v", err)
	}
	svc, now := slowGate(t)
	ss, err := svc.Samples(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]int{}
	for _, d := range metrics.ColonyCatalog {
		labels[d.Name] = len(d.Labels)
	}
	for _, s := range ss {
		n, ok := labels[s.Name]
		if !ok || n != len(s.Labels) {
			t.Errorf("sample %s with %d labels: catalog has %v (%d)", s.Name, len(s.Labels), ok, n)
		}
	}
	var buf bytes.Buffer
	if err := metrics.Write(&buf, metrics.Snapshot{At: now, Extra: ss}, "test"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `swarmwatch_tremble_ratio{station="gate:review",kind="gate"} 1`) {
		t.Errorf("exposition lacks the tremble series:\n%s", buf.String())
	}
}
