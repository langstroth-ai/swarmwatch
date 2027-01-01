package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestWrapEnvNesting(t *testing.T) {
	outer, err := wrapEnv([]string{"PATH=/bin", "OTEL_RESOURCE_ATTRIBUTES=team=a", "TRACEPARENT=00-abc-def-01"},
		"claude-code", "wrap_outer", "http://g:4317", "http://h:4318", "")
	if err != nil {
		t.Fatal(err)
	}
	o := envMap(outer)
	if o["SWARMWATCH_RUN_ID"] != "wrap_outer" || o["CLAUDE_CODE_ENABLE_TELEMETRY"] != "1" || o["OTEL_EXPORTER_OTLP_ENDPOINT"] != "http://g:4317" {
		t.Fatalf("outer env %v", o)
	}
	if o["OTEL_RESOURCE_ATTRIBUTES"] != "team=a,swarmwatch.run.id=wrap_outer" || o["TRACEPARENT"] != "00-abc-def-01" {
		t.Errorf("outer attrs %q traceparent %q", o["OTEL_RESOURCE_ATTRIBUTES"], o["TRACEPARENT"])
	}
	// A wrap inside the wrapped process: inherited run ids are replaced and
	// the outer run becomes the parent; settings the user already has win.
	inner, err := wrapEnv(append(outer, "OTEL_EXPORTER_OTLP_ENDPOINT=http://custom:4317"), "copilot-cli", "wrap_inner", "x", "y", "")
	if err != nil {
		t.Fatal(err)
	}
	i := envMap(inner)
	if i["OTEL_RESOURCE_ATTRIBUTES"] != "team=a,swarmwatch.run.id=wrap_inner,swarmwatch.run.parent_id=wrap_outer" {
		t.Errorf("inner attrs %q", i["OTEL_RESOURCE_ATTRIBUTES"])
	}
	if i["SWARMWATCH_RUN_ID"] != "wrap_inner" || i["OTEL_EXPORTER_OTLP_ENDPOINT"] != "http://custom:4317" || i["COPILOT_OTEL_ENABLED"] != "true" {
		t.Errorf("inner env %v", i)
	}
	if _, err := wrapEnv(nil, "nope", "r", "", "", ""); err == nil {
		t.Error("unknown runtime should fail")
	}
	if runtimeFor("/usr/local/bin/claude") != "claude-code" || runtimeFor("copilot") != "copilot-cli" || runtimeFor("aider") != "" {
		t.Error("runtimeFor")
	}
}

func TestWrapRunsCommand(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	t.Setenv("SWARMWATCH_RUN_ID", "wrap_launcher")
	_, url := newOTLPSink(t) // never a real server on the default port
	out := t.TempDir() + "/env"
	err := runWrap(context.Background(), []string{"-runtime", "none", "-http", url, "--", "sh", "-c",
		`printf '%s\n%s' "$SWARMWATCH_RUN_ID" "$OTEL_RESOURCE_ATTRIBUTES" > "$0"; exit 3`, out}, &bytes.Buffer{})
	var ee exitError
	if !errors.As(err, &ee) || ee.code != 3 {
		t.Fatalf("err = %v, want exit status 3", err)
	}
	b, rerr := os.ReadFile(out)
	if rerr != nil {
		t.Fatal(rerr)
	}
	lines := strings.Split(string(b), "\n")
	if !strings.HasPrefix(lines[0], "wrap_") || lines[0] == "wrap_launcher" ||
		!strings.Contains(lines[1], "swarmwatch.run.parent_id=wrap_launcher") || !strings.Contains(lines[1], "swarmwatch.run.id="+lines[0]) {
		t.Errorf("child saw %q", lines)
	}
	t.Setenv("CLAUDE_CODE_ENABLE_TELEMETRY", "")
	os.Unsetenv("CLAUDE_CODE_ENABLE_TELEMETRY")
	var buf bytes.Buffer
	if err := runWrap(context.Background(), []string{"-print-env", "--", "claude"}, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "export CLAUDE_CODE_ENABLE_TELEMETRY=1") {
		t.Errorf("print-env: %s", buf.String())
	}
}

// The wrapped agent never sees swarmwatch's tokens or token files; the
// variables a nested wrap needs, and everything else, pass through.
func TestWrapEnvWithholdsSwarmwatchSecrets(t *testing.T) {
	parent := []string{
		"SWARMWATCH_API_TOKEN=api-secret", "SWARMWATCH_INGEST_TOKEN=ingest-secret",
		"SWARMWATCH_INGEST_TOKEN_FILE=/run/secrets/ingest", "SWARMWATCH_INGEST_TOKENS_DIR=/run/secrets/tokens",
		"SWARMWATCH_METRICS_TOKEN_FILE=/run/secrets/metrics", "swarmwatch_api_token=lower-secret",
		"SWARMWATCH_HOST_NAME=laptop", "SWARMWATCH_URL=http://127.0.0.1:7317", "SWARMWATCH_RUN_ID=wrap_outer",
		"PATH=/usr/bin", "OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20x",
	}
	env, err := wrapEnv(parent, "claude-code", "wrap_inner", "http://127.0.0.1:4317", "http://127.0.0.1:4318", "")
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(env)
	for _, k := range []string{"SWARMWATCH_API_TOKEN", "SWARMWATCH_INGEST_TOKEN", "SWARMWATCH_INGEST_TOKEN_FILE",
		"SWARMWATCH_INGEST_TOKENS_DIR", "SWARMWATCH_METRICS_TOKEN_FILE", "swarmwatch_api_token"} {
		if _, ok := got[k]; ok {
			t.Errorf("child gets %s", k)
		}
	}
	for _, v := range env {
		if strings.Contains(v, "secret") {
			t.Errorf("child env carries a secret: %q", v)
		}
	}
	if got["SWARMWATCH_HOST_NAME"] != "laptop" || got["SWARMWATCH_URL"] == "" || got["SWARMWATCH_RUN_ID"] != "wrap_inner" ||
		got["PATH"] != "/usr/bin" || got["OTEL_EXPORTER_OTLP_HEADERS"] == "" {
		t.Errorf("child env lost a variable it needs: %v", got)
	}
	if !strings.Contains(got["OTEL_RESOURCE_ATTRIBUTES"], "swarmwatch.run.parent_id=wrap_outer") {
		t.Errorf("parent run lost: %q", got["OTEL_RESOURCE_ATTRIBUTES"])
	}
}
