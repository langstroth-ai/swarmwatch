// Package testfixtures locates and loads the golden fixtures under testdata/
// for tests in any package.
package testfixtures

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/normalize"
)

// Fixture file names under testdata/otlp.
const (
	ClaudeCodeTwoSubagents  = "claude-code-2.1.312-two-subagents.jsonl"
	ClaudeCodeAsyncSubagent = "claude-code-2.1.312-async-subagent.jsonl"
	CopilotTaskSubagent     = "copilot-cli-1.0.106-task-subagent.jsonl"

	// WS1 captures (real, sanitised).
	ClaudeCodeAPIError        = "claude-code-2.1.312-api-error.jsonl"
	ClaudeCodeNestedSubagents = "claude-code-2.1.312-nested-subagents.jsonl"
	ClaudeCodeTracesOff       = "claude-code-2.1.312-traces-off-async-subagent.jsonl"
	CopilotSingleTurn         = "copilot-cli-1.0.111-single-turn.jsonl"
	CodexSingleTurn           = "codex-0.145.0-single-turn.jsonl"
	CodexModelNotFound        = "codex-0.145.0-model-not-found.jsonl"
	// Traces on, one spawn_agent sub-agent that runs a shell command.
	CodexSubagent = "codex-0.145.0-subagent.jsonl"

	// Antigravity CLI (agy) 1.5.14 has no OpenTelemetry: swarmwatch wrap
	// turned a real print-mode run (one file read) into these spans, plus
	// wrap's exit record. The agy transcript it read is
	// testdata/agy/agy-1.5.14-read-file.stream.jsonl.
	AgyReadFile = "agy-1.5.14-read-file.jsonl"

	// WS1 synthetic fixtures (go run ./tools/synthfixtures); replace with
	// real captures when available.
	ClaudeCodeRefusalSynthetic = "claude-code-2.1.312-synthetic-api-refusal.jsonl"
	CopilotErrorsSynthetic     = "copilot-cli-1.0.111-synthetic-errors-shutdown.jsonl"
	GeminiSessionSynthetic     = "gemini-cli-synthetic-session.jsonl"
	BedrockAccountSynthetic    = "genai-synthetic-bedrock-account.jsonl"
)

// Root returns the repository's testdata directory.
func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "testdata")
}

// Path returns the path of a file under testdata.
func Path(elem ...string) string { return filepath.Join(append([]string{Root()}, elem...)...) }

// OTLP returns the path of an OTLP fixture.
func OTLP(name string) string { return Path("otlp", name) }

// Load replays an OTLP fixture through the normaliser.
func Load(t testing.TB, name string) model.Batch {
	t.Helper()
	acc := &normalize.Accumulator{}
	if err := ingest.ReplayFile(context.Background(), OTLP(name), acc); err != nil {
		t.Fatalf("replay %s: %v", name, err)
	}
	return acc.B
}
