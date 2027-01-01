package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// swarmwatch env must never turn on content capture (DESIGN.md §11).
func TestEnvNeverEnablesContent(t *testing.T) {
	for _, rt := range []string{"claude-code", "copilot-cli", "gemini-cli", "codex"} {
		var out bytes.Buffer
		if err := runEnv(context.Background(), []string{rt}, &out); err != nil {
			t.Fatal(err)
		}
		s := out.String()
		for _, bad := range []string{"OTEL_LOG_USER_PROMPTS", "OTEL_LOG_TOOL", "CAPTURE_CONTENT", "CAPTURE_MESSAGE_CONTENT"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s: env sets %s", rt, bad)
			}
		}
		if !strings.Contains(s, "127.0.0.1:43") {
			t.Errorf("%s: no endpoint:\n%s", rt, s)
		}
		if strings.Contains(s, "LOG_PROMPTS=true") || strings.Contains(s, "log_user_prompt = true") {
			t.Errorf("%s: prompt logging on:\n%s", rt, s)
		}
	}
	var gem bytes.Buffer
	if err := runEnv(context.Background(), []string{"gemini-cli"}, &gem); err != nil || !strings.Contains(gem.String(), "GEMINI_TELEMETRY_LOG_PROMPTS=false") {
		t.Errorf("gemini-cli must turn prompt logging off explicitly:\n%s", gem.String())
	}
	if err := runEnv(context.Background(), []string{"nope"}, &bytes.Buffer{}); err == nil {
		t.Error("unknown runtime accepted")
	}
}
