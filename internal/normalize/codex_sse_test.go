package normalize_test

import (
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/normalize"
)

// Against an SSE provider Codex logs one codex.sse_event per streamed
// delta. Deltas are dropped; the stream's other events, the completed
// event (usage) and any error are kept.
func TestCodexSSEDeltasDropped(t *testing.T) {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("service.name", "codex_exec")
	lrs := rl.ScopeLogs().AppendEmpty().LogRecords()
	add := func(kind string, extra map[string]string) {
		lr := lrs.AppendEmpty()
		lr.SetEventName("event codex-otel/src/events.rs:1")
		at := lr.Attributes()
		at.PutStr("event.name", "codex.sse_event")
		at.PutStr("conversation.id", "0199a000-0000-7000-8000-000000000001")
		at.PutStr("event.kind", kind)
		for k, v := range extra {
			at.PutStr(k, v)
		}
	}
	add("response.created", nil)
	for i := 0; i < 300; i++ {
		add("response.output_text.delta", nil)
		add("response.reasoning_text.delta", nil)
	}
	add("response.output_item.done", nil)
	add("response.completed", map[string]string{"input_token_count": "120", "output_token_count": "40", "cached_token_count": "20"})
	add("response.output_text.delta", map[string]string{"error.message": `{"type":"error","status":500,"error":{"code":"server_error"}}`})

	evs := normalize.Logs(ld)
	kinds := map[string]int{}
	var usage model.Usage
	errs := 0
	for _, e := range evs {
		kinds[e.Attributes["event.kind"]]++
		if e.Usage.Reported {
			usage.Add(e.Usage)
		}
		if e.Outcome == model.OutcomeError {
			errs++
		}
	}
	if len(evs) != 4 || kinds["response.created"] != 1 || kinds["response.output_item.done"] != 1 || kinds["response.completed"] != 1 {
		t.Fatalf("kept %d events %v, want created, output_item.done, completed and the error", len(evs), kinds)
	}
	if errs != 1 {
		t.Errorf("errors kept = %d, want 1 (a failed delta is not noise)", errs)
	}
	if usage.InputTokens != 100 || usage.CacheReadTokens != 20 || usage.OutputTokens != 40 {
		t.Errorf("usage %+v", usage)
	}
}
