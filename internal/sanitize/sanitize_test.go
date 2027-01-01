package sanitize

import (
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func TestAttrs(t *testing.T) {
	s := New()
	m := pcommon.NewMap()
	m.PutStr("user.email", "someone@example.com")
	m.PutStr("host.name", "laptop.local")
	m.PutStr("prompt", "secret prompt")
	m.PutStr("session.id", "1f473962-3114-42f4-80b2-3af05fa6b0e8")
	m.PutStr("user.id", strings.Repeat("ab", 32))
	m.PutStr("cwd", "/private/tmp/work")
	m.PutStr("code.file.path", "/Users/runner/.cargo/registry/src/x.rs")
	m.PutStr("error.message", `{"type":"error","status":400,"error":{"type":"invalid_request_error","message":"secret text","code":"model_not_found"}}`)
	m.PutStr("error", "invalid x-api-key for someone")
	s.Attrs(m)

	for _, k := range []string{"user.email", "host.name"} {
		if _, ok := m.Get(k); ok {
			t.Errorf("%s not removed", k)
		}
	}
	get := func(k string) string { v, _ := m.Get(k); return v.Str() }
	if get("prompt") != Redacted || get("error") != Redacted {
		t.Errorf("content not redacted: %q %q", get("prompt"), get("error"))
	}
	if sid := get("session.id"); sid == "1f473962-3114-42f4-80b2-3af05fa6b0e8" || len(sid) != 36 {
		t.Errorf("session id not faked with same shape: %q", sid)
	}
	if uid := get("user.id"); uid == strings.Repeat("ab", 32) || len(uid) != 64 {
		t.Errorf("user.id not faked: %q", uid)
	}
	if get("cwd") != "<PATH>" {
		t.Errorf("cwd = %q", get("cwd"))
	}
	if p := get("code.file.path"); strings.Contains(p, "/Users/") || !strings.HasPrefix(p, "~/") {
		t.Errorf("home dir not scrubbed: %q", p)
	}
	em := get("error.message")
	if strings.Contains(em, "secret") || !strings.Contains(em, `"code":"model_not_found"`) || !strings.Contains(em, `"status":400`) {
		t.Errorf("error envelope = %q", em)
	}
}

// Ids map consistently across records and signals, so joins survive.
func TestConsistentIDs(t *testing.T) {
	s := New()
	const id = "req_011Ch1YnSHCSquyM7J9fPd1B"
	td := ptrace.NewTraces()
	sp := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.Attributes().PutStr("request_id", id)
	sp.Status().SetMessage("failed for /home/alice/project")
	ld := plog.NewLogs()
	lr := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr.Attributes().PutStr("request_id", id)
	s.Traces(td)
	s.Logs(ld)
	a, _ := sp.Attributes().Get("request_id")
	b, _ := lr.Attributes().Get("request_id")
	if a.Str() == id || a.Str() != b.Str() || !strings.HasPrefix(a.Str(), "req_fx") {
		t.Errorf("request ids %q / %q", a.Str(), b.Str())
	}
	if msg := sp.Status().Message(); strings.Contains(msg, "alice") {
		t.Errorf("status message not scrubbed: %q", msg)
	}
}

func TestAgyStreamLine(t *testing.T) {
	s := New()
	in := `{"event":"step_update","step_update":{"conversation_id":"19fbe56e-0d5c-46a2-9bc1-21caea83b783","step_index":2,` +
		`"state":"DONE","step_type":"tool","tool_name":"read_file","duration_seconds":0.083118,` +
		`"tool_info":{"name":"read_file","parameters":{"Path":"/Users/someone/a.txt"},"output":"1 lines"},"text_delta":"hi <b>"}}`
	out := string(s.AgyStreamLine([]byte(in)))
	for _, bad := range []string{"someone", "a.txt", "1 lines", "hi <b>", "19fbe56e"} {
		if strings.Contains(out, bad) {
			t.Errorf("kept %q: %s", bad, out)
		}
	}
	for _, keep := range []string{`"tool_name":"read_file"`, `"duration_seconds":0.083118`, `"step_index":2`, `"parameters":"<REDACTED>"`} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %s: %s", keep, out)
		}
	}
	if s.AgyStreamLine([]byte("AGY_ERROR: x")) != nil {
		t.Error("non-JSON line kept")
	}
}
