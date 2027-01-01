package helm_test

import (
	"os"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
)

// The chart's PrometheusRule ships the binary's self-health rules
// verbatim; regenerate with:
//
//	SWARMWATCH_WRITE_RULES=1 go test ./deploy/helm -run SelfRules
func TestChartSelfRulesMatchBinary(t *testing.T) {
	const f = "swarmwatch/files/self-rules.yaml"
	want := alert.SelfRules()
	if os.Getenv("SWARMWATCH_WRITE_RULES") == "1" {
		if err := os.WriteFile(f, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s is stale; regenerate it (see the test comment)", f)
	}
}

func TestPrometheusRuleRendering(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "kind: PrometheusRule") {
		t.Fatal("PrometheusRule rendered by default (needs the operator CRDs)")
	}
	out, err = render(t, "prometheusRule.enabled=true")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	pr := doc(out, "kind: PrometheusRule")
	for _, name := range alert.SelfRuleNames() {
		if !strings.Contains(pr, "alert: "+name) {
			t.Errorf("PrometheusRule lacks %s", name)
		}
	}
	if !strings.Contains(pr, "{{ $labels.reason }}") {
		t.Error("rule annotations were templated by helm")
	}
}
