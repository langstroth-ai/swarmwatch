package main

import (
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The connect guide lives in three places: docs/connecting-agents.md, the
// README section and the help topics agents and connect. This keeps them
// covering the same runtimes, flags, variables and host-name rules as the
// code, and the Hosts page's source labels in step with the docs.
func TestConnectDocsInSync(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	page := read("../../docs/connecting-agents.md")
	readme := read("../../README.md")
	agents, _ := topicText("agents")
	connect, _ := topicText("connect")
	topics := agents + connect

	must := func(where, text string, words ...string) {
		t.Helper()
		for _, w := range words {
			if !strings.Contains(text, w) {
				t.Errorf("%s does not mention %q", where, w)
			}
		}
	}
	// Every runtime env knows, and every variable it sets.
	for _, rt := range envRuntimes {
		must("docs page", page, rt)
		must("help agents", agents, rt)
		must("README", readme, rt)
		env, _ := runtimeEnv(rt, "g", "h")
		for k := range env {
			must("docs page", page, k)
			must("help agents", agents, k)
		}
	}
	// Every flag of env and wrap, and the serve flags the guide relies on.
	for _, cmd := range []string{"env", "wrap"} {
		c, _ := findCommand(cmd)
		for _, f := range flagNames(c) {
			must("docs page", page, "-"+f)
			must("help agents/connect", topics, "-"+f)
		}
	}
	for _, f := range []string{"-hosts-config", "-tokens-dir", "-token-reload-interval", "-scrape-config", "-scrape", "-otlp-advertise-http", "-otlp-tls-cert"} {
		must("docs page", page, f)
		must("help agents/connect", topics, f)
	}
	shared := []string{"SWARMWATCH_HOST_NAME", "SWARMWATCH_HOSTS_CONFIG", "OTEL_EXPORTER_OTLP_HEADERS", "OTEL_RESOURCE_ATTRIBUTES",
		"SWARMWATCH_INGEST_TOKEN_FILE", "OTEL_EXPORTER_OTLP_CERTIFICATE", "swarmwatch.host.name", "swarmwatch.host.source",
		"traceparent", "swarmwatch ligus", "swarmwatch verify", "swarmwatch status", "networkPolicy.ingressFrom", "hosts.sources"}
	must("docs page", page, shared...)
	must("help agents/connect", topics, shared...)
	must("README", readme, "SWARMWATCH_HOST_NAME", "-hosts-config", "docs/connecting-agents.md", "swarmwatch help connect")
	// The privacy promise, said plainly everywhere.
	must("docs page", page, "No content is ever captured")
	must("help agents", agents, "NO CONTENT IS EVER CAPTURED")
	must("README", readme, "No content is ever captured")
	// The Hosts page's labels are the ones the docs explain.
	ui := read("../../ui/src/Health.tsx")
	labels := regexp.MustCompile(`return "(name from [^"]+)"`).FindAllStringSubmatch(ui, -1)
	if len(labels) != 3 {
		t.Fatalf("hostSourceLabel: found %d labels, want 3", len(labels))
	}
	for _, l := range labels {
		must("docs page", page, l[1])
	}
}

func flagNames(c command) []string {
	var out []string
	fs := c.flags()
	fs.VisitAll(func(f *flag.Flag) { out = append(out, f.Name) })
	return out
}
