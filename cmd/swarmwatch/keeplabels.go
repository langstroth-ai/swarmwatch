package main

import (
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/cost"
)

// keepMetricLabels is the set of metric label names kept on ingest besides
// redact's built-in allowlist: the -keep-metric-labels list, and every
// label the operator's own config matches on (cost power metrics, metric
// alert rules, homeostasis bands), so a configured match never silently
// stops matching.
func keepMetricLabels(flag string, ac alert.Config, cc colony.Config, cfg *cost.Config) map[string]bool {
	out := map[string]bool{}
	for _, l := range strings.Split(flag, ",") {
		if l = strings.TrimSpace(l); l != "" {
			out[l] = true
		}
	}
	for _, r := range ac.Rules {
		for k := range r.Match {
			out[k] = true
		}
	}
	for _, b := range cc.Homeostasis.Bands {
		for k := range b.Match {
			out[k] = true
		}
	}
	if cfg != nil {
		for _, h := range cfg.Hosts {
			for _, p := range h.Power {
				for k := range p.Labels {
					out[k] = true
				}
			}
		}
	}
	return out
}
