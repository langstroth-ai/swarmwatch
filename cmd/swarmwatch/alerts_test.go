package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
)

func TestAlertsCommand(t *testing.T) {
	var out bytes.Buffer
	if err := runAlerts(context.Background(), []string{"defaults"}, &out); err != nil {
		t.Fatal(err)
	}
	var c alert.Config
	if err := json.Unmarshal(out.Bytes(), &c); err != nil || len(c.Rules) != len(alert.DefaultRules()) {
		t.Fatalf("defaults: %v", err)
	}
	out.Reset()
	if err := runAlerts(context.Background(), []string{"rules"}, &out); err != nil || !strings.Contains(out.String(), "groups:") {
		t.Fatalf("rules: %v\n%s", err, out.String())
	}
	if err := runAlerts(context.Background(), []string{"bogus"}, &out); err == nil {
		t.Fatal("unknown subcommand accepted")
	}
}
