package normalize_test

import (
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/langstroth-ai/swarmwatch/internal/normalize"
)

// A plain OTel logging bridge sends free text as the log body with no event
// name ("user asked: <prompt>"). The body must not become events.name,
// which is stored and indexed; only an identifier-shaped body may.
func TestFreeTextLogBodyNotUsedAsEventName(t *testing.T) {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("service.name", "my-agent")
	lrs := rl.ScopeLogs().AppendEmpty().LogRecords()
	lrs.AppendEmpty().Body().SetStr("user asked: canary-log-body-prompt please refactor")
	lrs.AppendEmpty().Body().SetStr("my_agent.tool_decision")
	evs := normalize.Logs(ld)
	if len(evs) != 2 {
		t.Fatalf("events: %d", len(evs))
	}
	for _, ev := range evs {
		if strings.Contains(ev.Name, "canary") {
			t.Errorf("free-text body stored as event name: %q", ev.Name)
		}
	}
	if evs[1].Name != "my_agent.tool_decision" {
		t.Errorf("identifier body: name %q", evs[1].Name)
	}
}
