package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const ep = "http://127.0.0.1:4318"

func TestMergeCodexConfigAppendsTable(t *testing.T) {
	in := "model = \"gpt-5.4\"\n\n[mcp_servers.x]\ncommand = \"x\"\n"
	out, err := mergeCodexConfig(in, ep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, in) || strings.Count(out, "[otel]") != 1 {
		t.Fatalf("merged:\n%s", out)
	}
	if !strings.Contains(out, `exporter = { otlp-http = { endpoint = "http://127.0.0.1:4318/v1/logs", protocol = "binary" } }`) ||
		!strings.Contains(out, "log_user_prompt = false") {
		t.Errorf("missing keys:\n%s", out)
	}
	again, err := mergeCodexConfig(out, ep)
	if err != nil || again != out {
		t.Errorf("merge is not idempotent:\n%s\n%v", again, err)
	}
}

func TestMergeCodexConfigUpdatesExistingTable(t *testing.T) {
	in := "[otel]\nenvironment = \"prod\"\nlog_user_prompt = true\nexporter = \"none\"\n\n[tui]\nx = 1\n"
	out, err := mergeCodexConfig(in, ep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "[otel]") != 1 || strings.Count(out, "log_user_prompt") != 1 || strings.Count(out, "exporter = ") != 3 {
		t.Fatalf("duplicated keys:\n%s", out)
	}
	if strings.Contains(out, "log_user_prompt = true") || !strings.Contains(out, `environment = "prod"`) {
		t.Errorf("wrong merge:\n%s", out)
	}
	otel, tui := strings.Index(out, "[otel]"), strings.Index(out, "[tui]")
	if mi := strings.Index(out, "metrics_exporter"); mi < otel || mi > tui {
		t.Errorf("added key outside the [otel] table:\n%s", out)
	}
	if !strings.HasSuffix(out, "[tui]\nx = 1\n") {
		t.Errorf("other tables changed:\n%s", out)
	}
}

func TestMergeCodexConfigRefusesDottedForms(t *testing.T) {
	for _, in := range []string{"otel.environment = \"x\"\n", "[otel.exporter.otlp-http]\nendpoint = \"x\"\n"} {
		if _, err := mergeCodexConfig(in, ep); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestCodexEnvWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("model = \"m\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runEnv(context.Background(), []string{"-codex-config", path, "-write", "codex"}, &out); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	bak, _ := os.ReadFile(path + ".bak")
	if !strings.Contains(string(got), "[otel]") || string(bak) != "model = \"m\"\n" {
		t.Errorf("config:\n%s\nbackup:\n%s", got, bak)
	}
	out.Reset()
	if err := runEnv(context.Background(), []string{"codex"}, &out); err != nil || !strings.Contains(out.String(), "[otel]") {
		t.Errorf("codex env = %q, %v", out.String(), err)
	}
}
