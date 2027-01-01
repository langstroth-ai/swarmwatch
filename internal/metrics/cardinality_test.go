package metrics_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Agent and runtime names come from telemetry. A sender minting a new agent
// name per request would explode /metrics and the scraping Prometheus, and
// one invalid-UTF-8 name would make the whole exposition unparseable.
func TestMetricsLabelCardinalityAndUTF8(t *testing.T) {
	var s metrics.Snapshot
	for i := 0; i < 5000; i++ {
		s.Turns = append(s.Turns, store.TurnCount{Runtime: "claude-code", Agent: fmt.Sprintf("agent-%d", i), Turns: 1})
	}
	s.Turns = append(s.Turns, store.TurnCount{Runtime: "claude-code", Agent: "bad\xff\xfename", Turns: 1})
	var buf bytes.Buffer
	if err := metrics.Write(&buf, s, "test"); err != nil {
		t.Fatal(err)
	}
	p := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := p.TextToMetricFamilies(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("exposition does not parse: %v", err)
	}
	f := fams["swarmwatch_agent_turns_total"]
	if f == nil {
		t.Fatal("no turns family")
	}
	if n := len(f.GetMetric()); n > metrics.MaxSeriesPerFamily+1 {
		t.Errorf("turns family has %d series, cap %d", n, metrics.MaxSeriesPerFamily)
	}
	var total float64
	for _, m := range f.GetMetric() {
		total += m.GetCounter().GetValue()
	}
	if total != 5001 {
		t.Errorf("overflow lost counts: total %v", total)
	}
}
