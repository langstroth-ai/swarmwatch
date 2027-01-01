package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
)

type alertsOpts struct{ config string }

func (o *alertsOpts) flags() *flag.FlagSet {
	fs := newFlagSet("alerts")
	fs.StringVar(&o.config, "config", "", "alert config file, the same JSON serve -alerts reads (default: built-in rules)")
	return fs
}

// runAlerts prints the alert config or its Prometheus rule-file form.
func runAlerts(_ context.Context, args []string, stdout io.Writer) error {
	var o alertsOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if subHelpRequested(stdout, "alerts", fs.Args()) {
		return flag.ErrHelp
	}
	switch fs.Arg(0) {
	case "defaults", "rules":
	default:
		return usagef("alerts", "want a subcommand: defaults or rules")
	}
	cfg, err := alert.LoadConfig(o.config)
	if err != nil {
		return err
	}
	switch fs.Arg(0) {
	case "defaults":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(alert.Config{Rules: alert.DefaultRules()})
	case "rules":
		_, err := io.WriteString(stdout, alert.PromRules(cfg.Rules))
		return err
	}
	return nil
}
