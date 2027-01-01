package redact_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// legacyAttrs is what an older version (content denylist only) stored.
func legacyAttrs() map[string]string {
	a := map[string]string{
		"gen_ai.request.model": "model-x", "tool_name": "Bash", "swarmwatch.run.id": "run-1",
		"user.email":                    "h:0123456789abcdef01234567", // hashed by the old version: kept as is
		model.BillingAccountAttr:        "ba_0123456789abcdef",
		"end_user":                      sentinel + "@example.org", // a raw identity the old version kept
		"github.copilot.context.unused": "x",
	}
	for i, k := range leakKeys {
		a[k] = leakValues()[i%len(leakValues())]
	}
	return a
}

func scrubber(p redact.Policy) sqlite.Scrubber {
	return sqlite.Scrubber{Attrs: p.ScrubAttrs, Labels: p.ScrubLabels, AlertLabels: p.ScrubAlertLabels, Name: redact.Field}
}

// A database written before the allowlist is cleaned in place: spans,
// events, metric points, rollups and alerts lose every value the policy no
// longer keeps, hashes still join, and after Vacuum the file holds no old
// bytes.
func TestScrubExistingCleansLegacyRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "swarmwatch.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_700_000_000, 0)
	b := model.Batch{}
	for i := range 3000 { // more than one scrub batch
		b.Spans = append(b.Spans, model.Span{TraceID: "t", SpanID: string(rune('a'+i%26)) + strings.Repeat("x", i/26),
			Name: "execute_tool Bash", Kind: model.KindExecuteTool, Runtime: model.RuntimeClaudeCode, SessionID: "s",
			Start: t0, End: t0, Attributes: legacyAttrs()})
	}
	b.Spans = append(b.Spans, model.Span{TraceID: "t2", SpanID: "free", Name: "please refactor " + sentinel + " in the repo now",
		Kind: model.KindExecuteTool, Runtime: model.RuntimeClaudeCode, Start: t0, End: t0, Attributes: legacyAttrs()})
	b.Events = append(b.Events, model.Event{Name: "user typed " + sentinel + " into the prompt box", Runtime: "my-agent", Time: t0, Attributes: legacyAttrs()},
		model.Event{Name: "claude_code.tool_decision", Runtime: model.RuntimeClaudeCode, Time: t0, Attributes: legacyAttrs()})
	for i, l := range []map[string]string{
		{"model": "model-x", "type": "input", "path": "/srv/" + sentinel},
		{"model": "model-x", "type": "input", "command": sentinel},
		{"model": "model-x", "type": "input"},
	} {
		b.Metrics = append(b.Metrics, model.MetricPoint{Name: "claude_code.token.usage", Runtime: model.RuntimeClaudeCode,
			Time: t0.Add(time.Duration(i) * time.Second), Value: float64(i + 1), Labels: l})
	}
	b.Metrics = append(b.Metrics, model.MetricPoint{Name: "litellm_spend_metric_total", Runtime: "prometheus", Time: t0, Value: 1,
		Labels: map[string]string{"endpoint": "gw", "end_user": sentinel, "model": "model-x", "acme_note": sentinel}})
	if _, err := st.WriteBatch(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RollupMetrics(ctx, time.Hour, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAlerts(ctx, []store.Alert{{ID: "a1", Rule: "tokens", Severity: "warn", State: store.AlertFiring,
		Labels:  map[string]string{"model": "model-x", "path": "/srv/" + sentinel, "runtime": "claude-code"},
		Summary: "claude_code.token.usage{model=model-x,path=/srv/" + sentinel + "} = 3 (> 1)", Since: t0}}, nil,
		[]store.AlertTransition{{AlertID: "a1", Rule: "tokens", Severity: "warn", State: store.AlertFiring,
			Labels: map[string]string{"command": sentinel, "agent": "main"}, Summary: "x " + sentinel, At: t0}}); err != nil {
		t.Fatal(err)
	}
	if need, err := st.NeedsScrub(ctx); err != nil || !need {
		t.Fatalf("needs scrub: %v %v", need, err)
	}
	pol := redact.Policy{Salt: "scrub-test"}
	stats, err := st.ScrubExisting(ctx, scrubber(pol), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Spans != 3001 || stats.Events != 2 || stats.MetricPoints != 3 || stats.Rollups == 0 || stats.Alerts != 1 || stats.AlertHistory != 1 {
		t.Errorf("stats %+v", stats)
	}
	// Kept: allowed attributes, the old hash, the billing account id.
	sps, _, _, err := st.SessionRecords(ctx, store.SessionRef{Runtime: model.RuntimeClaudeCode, SessionID: "s"})
	if err != nil || len(sps) != 3000 {
		t.Fatalf("spans %d %v", len(sps), err)
	}
	a := sps[0].Attributes
	if a["gen_ai.request.model"] != "model-x" || a["tool_name"] != "Bash" || a["user.email"] != "h:0123456789abcdef01234567" ||
		a[model.BillingAccountAttr] != "ba_0123456789abcdef" || a["swarmwatch.run.id"] != "run-1" || len(a) != 5 {
		t.Errorf("kept attributes %v", a)
	}
	// Rollups of series that differed only in a dropped label merged.
	rs, err := st.MetricRollups(ctx, store.RollupQuery{Resolution: time.Hour, Name: "claude_code.token.usage"})
	if err != nil || len(rs) != 1 || rs[0].Count != 3 || rs[0].Sum != 6 {
		t.Fatalf("rollups %+v %v", rs, err)
	}
	// A second scrub changes nothing.
	if need, _ := st.NeedsScrub(ctx); need {
		t.Error("still needs a scrub")
	}
	if again, err := st.ScrubExisting(ctx, scrubber(pol), nil); err != nil || again.Total() != 0 {
		t.Errorf("second scrub %+v %v", again, err)
	}
	if err := st.Vacuum(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	grepFile(t, path, sentinel)
}
