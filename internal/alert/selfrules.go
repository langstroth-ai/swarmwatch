package alert

import (
	"fmt"
	"strconv"
	"strings"
)

// selfRule is a Prometheus rule over swarmwatch's own health metrics
// (metrics.SelfCatalog); see docs/adr/0006-resilience.md.
type selfRule struct {
	name, expr, forDur, severity, summary string
}

var selfRules = []selfRule{
	{"SwarmwatchBackupStale",
		`time() - swarmwatch_backup_last_success_timestamp_seconds > 2 * swarmwatch_backup_interval_seconds`,
		"15m", "warning", "No successful swarmwatch backup for over two backup intervals"},
	{"SwarmwatchBackupFailing", `increase(swarmwatch_backup_failures_total[1h]) > 0`,
		"", "warning", "swarmwatch backups failed in the last hour (see the server log)"},
	{"SwarmwatchDiskLow", `swarmwatch_disk_low == 1`,
		"1m", "critical", "swarmwatch is refusing ingest: the data volume is nearly full (senders are retrying)"},
	{"SwarmwatchDiskFilling", `swarmwatch_disk_free_bytes / swarmwatch_disk_total_bytes < 0.15`,
		"15m", "warning", "swarmwatch data volume under 15% free: {{ $value | humanizePercentage }}"},
	{"SwarmwatchIngestRefused",
		`sum by (reason) (rate(swarmwatch_ingest_requests_rejected_total{reason=~"overloaded|disk_low|store_error"}[5m])) > 0`,
		"10m", "warning", "swarmwatch is refusing OTLP ingest ({{ $labels.reason }}); senders retry but may fall behind"},
	{"SwarmwatchAssemblyLagging", `swarmwatch_assembly_lag_seconds > 300`,
		"10m", "warning", "swarmwatch run-graph assembly is over 5 minutes behind"},
}

// SelfRuleNames lists the self-health alert names.
func SelfRuleNames() []string {
	out := make([]string, len(selfRules))
	for i, r := range selfRules {
		out[i] = r.name
	}
	return out
}

// SelfRules renders the self-health rules as a YAML list of Prometheus
// rules (unindented; PromRules and the chart's PrometheusRule indent it).
func SelfRules() string {
	var b strings.Builder
	for _, r := range selfRules {
		fmt.Fprintf(&b, "- alert: %s\n  expr: %s\n", r.name, strconv.Quote(r.expr))
		if r.forDur != "" {
			fmt.Fprintf(&b, "  for: %s\n", r.forDur)
		}
		fmt.Fprintf(&b, "  labels:\n    severity: %s\n  annotations:\n    summary: %s\n", r.severity, strconv.Quote(r.summary))
	}
	return b.String()
}

func indent(s, pad string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = pad + l
	}
	return strings.Join(lines, "\n") + "\n"
}
