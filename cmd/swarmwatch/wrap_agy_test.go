package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/normalize"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func TestAgyPlan(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		f     agyFormat
		out   []string
		model string
	}{
		{[]string{"-p", "hi"}, agyRender, []string{"--output-format", "stream-json", "-p", "hi"}, ""},
		{[]string{"hi", "--print", "--model=gemini-3-pro"}, agyRender, []string{"--output-format", "stream-json", "hi", "--print", "--model=gemini-3-pro"}, "gemini-3-pro"},
		{[]string{"-p", "hi", "--output-format", "stream-json", "--model", "m1"}, agyStream, nil, "m1"},
		{[]string{"--prompt", "hi", "-output-format=json"}, agyJSON, nil, ""},
		{[]string{"-p", "hi", "--output-format", "text"}, agyAsIs, nil, ""},
		{[]string{"--model", "m2"}, agyAsIs, nil, "m2"}, // interactive
		{[]string{"mcp", "list"}, agyAsIs, nil, ""},
		{[]string{"-i", "hi"}, agyAsIs, nil, ""},
		{[]string{"--", "-p"}, agyAsIs, nil, ""},
	} {
		f, out, m := agyPlan(tc.args)
		want := tc.out
		if want == nil {
			want = tc.args
		}
		if f != tc.f || !reflect.DeepEqual(out, want) || m != tc.model {
			t.Errorf("agyPlan(%q) = %v %q %q, want %v %q %q", tc.args, f, out, m, tc.f, want, tc.model)
		}
	}
}

// clock returns a clock that advances one second per call from t0.
func clock(t0 time.Time) func() time.Time {
	var mu sync.Mutex
	n := 0
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		n++
		return t0.Add(time.Duration(n) * time.Second)
	}
}

var agyT0 = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func spansOf(t *testing.T, td ptrace.Traces) []model.Span {
	t.Helper()
	return normalize.Traces(td)
}

// The recorded agy 1.5.14 transcript (sanitised) becomes one turn with
// two model calls and one tool call; stream-json output passes through
// byte for byte.
func TestAgyRecordedStream(t *testing.T) {
	raw, err := os.ReadFile(testfixtures.Path("agy", "agy-1.5.14-read-file.stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	tr := newAgyTracker("", map[string]string{"swarmwatch.run.id": "wrap_t"})
	var out bytes.Buffer
	if err := agyCopy(bytes.NewReader(raw), &out, agyStream, tr, clock(agyT0)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), raw) {
		t.Error("stream-json output changed")
	}
	spans := spansOf(t, tr.take())
	kinds := map[model.Kind]int{}
	var usage model.Usage
	for _, s := range spans {
		kinds[s.Kind]++
		if s.Runtime != model.RuntimeAgy || s.SessionID == "" || s.Attributes["swarmwatch.run.id"] != "wrap_t" {
			t.Errorf("span %s: runtime %q session %q attrs %v", s.Name, s.Runtime, s.SessionID, s.Attributes)
		}
		if s.Kind == model.KindChat {
			usage.Add(s.Usage)
		}
		if s.Kind == model.KindExecuteTool && s.ToolName != "read_file" {
			t.Errorf("tool %q", s.ToolName)
		}
		if s.Outcome == model.OutcomeError {
			t.Errorf("span %s failed", s.Name)
		}
	}
	if kinds[model.KindInvokeAgent] != 1 || kinds[model.KindChat] != 2 || kinds[model.KindExecuteTool] != 1 {
		t.Errorf("kinds %v", kinds)
	}
	// = the result's totals: 18313 input (uncached), 14002 cache read,
	// 137 output of which 91 thinking.
	if usage.InputTokens != 18313 || usage.CacheReadTokens != 14002 || usage.OutputTokens != 137 || usage.ReasoningTokens != 91 {
		t.Errorf("usage %+v", usage)
	}
}

const agySecret = "SECRET-CONTENT"

func agyLines(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

var agySynthetic = agyLines(
	`{"event":"init","conversation_id":"c-main","init":{"cwd":"/x/`+agySecret+`","tools":["read_file"]}}`,
	`{"event":"step_update","step_update":{"conversation_id":"c-main","step_index":0,"state":"DONE","step_type":"user_input"}}`,
	`{"event":"step_update","step_update":{"conversation_id":"c-main","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"ready"}}`,
	`{"event":"step_update","step_update":{"conversation_id":"c-main","step_index":1,"state":"DONE","step_type":"agent_response","duration_seconds":2,"usage":{"input_tokens":100,"output_tokens":20,"thinking_tokens":5,"cache_read_tokens":0}}}`,
	`{"event":"step_update","step_update":{"conversation_id":"c-main","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"`+agySecret+`"}}}}`,
	`not json: passed through`,
	`{"event":"step_update","step_update":{"conversation_id":"c-main","step_index":2,"state":"ERROR","step_type":"tool","tool_name":"run_command","duration_seconds":0.5,"tool_info":{"output":"`+agySecret+`"}}}`,
	`{"event":"step_update","step_update":{"conversation_id":"c-sub","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"subagent text","duration_seconds":1,"usage":{"input_tokens":10,"output_tokens":2}}}`,
	`{"event":"step_update","step_update":{"conversation_id":"c-main","step_index":3,"state":"ACTIVE","step_type":"agent_response","text_delta":"hel"}}`,
	`{"event":"step_update","step_update":{"conversation_id":"c-main","step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"lo","duration_seconds":1,"usage":{"input_tokens":50,"output_tokens":3,"cache_read_tokens":100}}}`,
	`{"event":"result","result":{"conversation_id":"c-main","status":"SUCCESS","response":"ready`+agySecret+`hello","duration_seconds":9,"num_turns":1,"usage":{"input_tokens":160,"output_tokens":25,"cache_read_tokens":100}}}`,
)

// Without --output-format, wrap prints what agy's text mode prints, and no
// prompt, response or tool text reaches the spans.
func TestAgyRenderAndPrivacy(t *testing.T) {
	tr := newAgyTracker("gemini-test", nil)
	var out bytes.Buffer
	if err := agyCopy(strings.NewReader(agySynthetic), &out, agyRender, tr, clock(agyT0)); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "ready\nnot json: passed through\nhello\n"; got != want {
		t.Errorf("text %q, want %q", got, want)
	}
	td := tr.take()
	b, _ := (&ptrace.JSONMarshaler{}).MarshalTraces(td)
	for _, s := range []string{agySecret, "ready", "hello", "subagent text", "/x/"} {
		if bytes.Contains(b, []byte(s)) {
			t.Errorf("spans carry %q", s)
		}
	}
	var tool, sub *model.Span
	spans := spansOf(t, td)
	for i, s := range spans {
		switch {
		case s.Kind == model.KindExecuteTool:
			tool = &spans[i]
		case s.AgentID == "c-sub":
			sub = &spans[i]
		case s.Kind == model.KindChat && s.Model != "gemini-test":
			t.Errorf("chat model %q", s.Model)
		}
	}
	if tool == nil || tool.Outcome != model.OutcomeError || tool.Attributes[model.ErrorTypeAttr] != "error" ||
		tool.End.Sub(tool.Start) != 500*time.Millisecond {
		t.Errorf("tool span %+v", tool)
	}
	if sub == nil || sub.SessionID != "c-main" {
		t.Errorf("subagent span %+v", sub)
	}
}

// A process that dies mid-turn: the turn and its running tool end as
// errors classed by the exit status.
func TestAgyUnfinishedTurn(t *testing.T) {
	lines := strings.SplitAfter(agySynthetic, "\n")
	tr := newAgyTracker("", nil)
	if err := agyCopy(strings.NewReader(strings.Join(lines[:5], "")), io.Discard, agyStream, tr, clock(agyT0)); err != nil {
		t.Fatal(err)
	}
	tr.finish(processExit{code: 3}, agyT0.Add(time.Minute))
	var turn, tool bool
	for _, s := range spansOf(t, tr.take()) {
		switch s.Kind {
		case model.KindInvokeAgent:
			turn = s.Outcome == model.OutcomeError && s.Attributes[model.ErrorTypeAttr] == "exit_3"
		case model.KindExecuteTool:
			tool = s.Outcome == model.OutcomeError && s.Attributes[model.ErrorTypeAttr] == "exit_3"
		}
	}
	if !turn || !tool {
		t.Errorf("turn %v tool %v", turn, tool)
	}
}

// --output-format json: one object, passed through; the turn and its total
// usage are reported.
func TestAgyJSONOutput(t *testing.T) {
	obj := "{\n  \"conversation_id\": \"c-json\",\n  \"status\": \"ERROR\",\n  \"finished_reason\": \"print_timeout\",\n" +
		"  \"duration_seconds\": 4,\n  \"usage\": {\"input_tokens\": 7, \"output_tokens\": 3}\n}\n"
	tr := newAgyTracker("", nil)
	var out bytes.Buffer
	if err := agyCopy(strings.NewReader(obj), &out, agyJSON, tr, clock(agyT0)); err != nil {
		t.Fatal(err)
	}
	if out.String() != obj {
		t.Errorf("json output changed: %q", out.String())
	}
	spans := spansOf(t, tr.take())
	if len(spans) != 2 {
		t.Fatalf("spans %+v", spans)
	}
	for _, s := range spans {
		if s.Kind == model.KindInvokeAgent && (s.Attributes[model.ErrorTypeAttr] != "print_timeout" || s.SessionID != "c-json") {
			t.Errorf("turn %+v", s)
		}
		if s.Kind == model.KindChat && (s.Usage.InputTokens != 7 || s.Usage.OutputTokens != 3) {
			t.Errorf("chat usage %+v", s.Usage)
		}
	}
}

// otlpSink is an OTLP/HTTP endpoint that keeps what it receives.
type otlpSink struct {
	mu     sync.Mutex
	traces []ptrace.Traces
	logs   []plog.Logs
	auth   []string
}

func newOTLPSink(t *testing.T) (*otlpSink, string) {
	s := &otlpSink{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/v1/traces":
			req := ptraceotlp.NewExportRequest()
			if err := req.UnmarshalProto(b); err != nil {
				t.Errorf("traces: %v", err)
			}
			s.traces = append(s.traces, req.Traces())
		case "/v1/logs":
			req := plogotlp.NewExportRequest()
			if err := req.UnmarshalProto(b); err != nil {
				t.Errorf("logs: %v", err)
			}
			s.logs = append(s.logs, req.Logs())
		}
	}))
	t.Cleanup(srv.Close)
	return s, srv.URL
}

func (s *otlpSink) exits(t *testing.T) []model.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []model.Event
	for _, ld := range s.logs {
		for _, ev := range normalize.Logs(ld) {
			if ev.Name == rungraph.EventRunExited {
				out = append(out, ev)
			}
		}
	}
	return out
}

// swarmwatch wrap -- agy -p ...: stream-json is added, the user sees text,
// swarmwatch gets the spans and the exit record.
func TestWrapAgyEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	sink, url := newOTLPSink(t)
	dir := t.TempDir()
	stream := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(stream, []byte(agySynthetic), 0o600); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\ncat " + stream + "\nexit 0\n"
	agy := filepath.Join(dir, "agy")
	if err := os.WriteFile(agy, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	defer func(w io.Writer) { wrapStdout = w }(wrapStdout)
	wrapStdout = &out
	t.Setenv("SWARMWATCH_RUN_ID", "")
	t.Setenv("SWARMWATCH_INGEST_TOKEN", "tok-1")
	if err := runWrap(context.Background(), []string{"-http", url, "--", agy, "-p", "hi"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if args, _ := os.ReadFile(argsFile); string(args) != "--output-format\nstream-json\n-p\nhi\n" {
		t.Errorf("agy ran with %q", args)
	}
	if out.String() != "ready\nnot json: passed through\nhello\n" {
		t.Errorf("user saw %q", out.String())
	}
	sink.mu.Lock()
	var spans []model.Span
	for _, td := range sink.traces {
		spans = append(spans, normalize.Traces(td)...)
	}
	auth := sink.auth
	sink.mu.Unlock()
	if len(spans) != 5 {
		t.Errorf("%d spans, want 5 (turn, 3 model calls, 1 tool)", len(spans))
	}
	for _, a := range auth {
		if a != "Bearer tok-1" {
			t.Errorf("authorization %q", a)
		}
	}
	ex := sink.exits(t)
	if len(ex) != 1 || ex[0].Attributes[rungraph.AttrExitCode] != "0" || ex[0].Runtime != model.RuntimeWrap ||
		ex[0].SessionID == "" || ex[0].SessionID != spans[0].Attributes["swarmwatch.run.id"] {
		t.Errorf("exit records %+v", ex)
	}
}

// Every wrapped command reports how it exited, whatever its runtime, and a
// missing server does not change the command's exit status.
func TestWrapReportsExit(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	sink, url := newOTLPSink(t)
	t.Setenv("SWARMWATCH_RUN_ID", "wrap_launcher")
	err := runWrap(context.Background(), []string{"-runtime", "none", "-http", url, "--", "sh", "-c", "exit 7"}, &bytes.Buffer{})
	var ee exitError
	if !errors.As(err, &ee) || ee.code != 7 {
		t.Fatalf("err = %v", err)
	}
	ex := sink.exits(t)
	if len(ex) != 1 || ex[0].Attributes[rungraph.AttrExitCode] != "7" || ex[0].Attributes[rungraph.AttrRunParentID] != "wrap_launcher" ||
		ex[0].Attributes[rungraph.AttrWrapRT] != "none" {
		t.Fatalf("exit records %+v", ex)
	}
	if err := runWrap(context.Background(), []string{"-runtime", "none", "-http", url, "--", "sh", "-c", "kill -9 $$"}, &bytes.Buffer{}); !errors.As(err, &ee) || ee.code != 255 {
		t.Fatalf("killed: %v", err)
	}
	if ex := sink.exits(t); len(ex) != 2 || ex[1].Attributes[rungraph.AttrExitSignal] != "SIGKILL" {
		t.Errorf("killed: exit records %+v", ex)
	}
	var stderr bytes.Buffer
	defer func(w io.Writer) { wrapStderr = w }(wrapStderr)
	wrapStderr = &stderr
	err = runWrap(context.Background(), []string{"-runtime", "none", "-http", "http://127.0.0.1:1", "--", "sh", "-c", "exit 0"}, &bytes.Buffer{})
	if err != nil || !strings.Contains(stderr.String(), "telemetry not sent") {
		t.Errorf("unreachable server: err %v, stderr %q", err, stderr.String())
	}
}

func TestEnvAgy(t *testing.T) {
	var buf bytes.Buffer
	if err := runEnv(context.Background(), []string{"agy"}, &buf); err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if !strings.HasPrefix(l, "#") {
			t.Errorf("not a comment (eval would run it): %q", l)
		}
	}
	if !strings.Contains(buf.String(), "swarmwatch wrap -- agy -p") {
		t.Errorf("env agy: %s", buf.String())
	}
	if runtimeFor("/home/x/.local/bin/agy") != "agy" {
		t.Error("runtimeFor agy")
	}
}
