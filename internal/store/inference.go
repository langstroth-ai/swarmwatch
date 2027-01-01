package store

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Inference calls (gateways and proxies): model-call spans that arrive
// without an agent session, e.g. from an inference gateway that exports
// one span per proxied request (GenAI conventions, server.address = the
// worker). They are stored with the other spans but never assembled into
// runs; InferenceCalls reads them back.

// InferenceCallFilter selects inference calls. Zero fields don't filter.
type InferenceCallFilter struct {
	Since, Until time.Time
	// TraceIDs keeps calls in these traces (calls that share a trace with
	// an agent run, through a forwarded traceparent).
	TraceIDs []string
	Limit    int // default 2000, max 10000
}

// InferenceStore is implemented by stores that can list inference calls.
type InferenceStore interface {
	// InferenceCalls lists session-less model-call spans from sources that
	// are not agent runtimes, newest first.
	InferenceCalls(ctx context.Context, f InferenceCallFilter) ([]model.Span, error)
}

// AgentRuntimes are the runtimes whose session-less spans are an agent's
// own bookkeeping (Codex calls before its conversation starts), not calls
// a gateway served; InferenceCalls leaves them out, with TestRuntimes.
var AgentRuntimes = []string{model.RuntimeClaudeCode, model.RuntimeCopilotCLI, model.RuntimeCodex,
	model.RuntimeGeminiCLI, model.RuntimeLigus}
