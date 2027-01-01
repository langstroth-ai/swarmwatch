package metrics_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

var metricRef = regexp.MustCompile(`swarmwatch_[a-z0-9_]+`)

// The provisioned Grafana dashboards may only chart metrics /metrics
// exposes, must be generic (no hostnames or IPs) and must have unique uids.
func TestGrafanaDashboards(t *testing.T) {
	dir := filepath.Join(testfixtures.Root(), "..", "deploy", "grafana", "dashboards")
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) < 3 {
		t.Fatalf("dashboards: %v %v", files, err)
	}
	names := metrics.Names()
	used := map[string]bool{}
	uids := map[string]bool{}
	ip := regexp.MustCompile(`\b(\d{1,3}\.){3}\d{1,3}\b`)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if ip.Match(raw) {
			t.Errorf("%s: contains an IP address", f)
		}
		var d struct {
			UID    string `json:"uid"`
			Title  string `json:"title"`
			Panels []struct {
				Type    string `json:"type"`
				Title   string `json:"title"`
				Targets []struct {
					Expr string `json:"expr"`
				} `json:"targets"`
			} `json:"panels"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if d.UID == "" || uids[d.UID] || !strings.HasPrefix(d.Title, "swarmwatch") {
			t.Errorf("%s: uid %q title %q", f, d.UID, d.Title)
		}
		uids[d.UID] = true
		for _, p := range d.Panels {
			if p.Type == "row" {
				continue
			}
			if len(p.Targets) == 0 {
				t.Errorf("%s: panel %q has no query", f, p.Title)
			}
			for _, tg := range p.Targets {
				if strings.Count(tg.Expr, "(") != strings.Count(tg.Expr, ")") || strings.Count(tg.Expr, "{") != strings.Count(tg.Expr, "}") {
					t.Errorf("%s: unbalanced expr %q", f, tg.Expr)
				}
				refs := metricRef.FindAllString(tg.Expr, -1)
				if len(refs) == 0 {
					t.Errorf("%s: panel %q queries no swarmwatch metric", f, p.Title)
				}
				for _, m := range refs {
					if !names[m] {
						t.Errorf("%s: panel %q uses unknown metric %s", f, p.Title, m)
					}
					used[m] = true
				}
			}
		}
	}
	// The headline metrics are all charted somewhere.
	for _, m := range []string{"swarmwatch_agent_turns_total", "swarmwatch_cost_usd_total", "swarmwatch_runs",
		"swarmwatch_inference_spec_decode_acceptance", "swarmwatch_plan_window_used_ratio", "swarmwatch_alerts"} {
		if !used[m] {
			t.Errorf("no dashboard charts %s", m)
		}
	}
	for _, p := range []string{"provisioning/dashboards/swarmwatch.yaml", "provisioning/datasources/swarmwatch.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, "..", p)); err != nil {
			t.Error(err)
		}
	}
}
