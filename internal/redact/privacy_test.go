package redact_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/ligus"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// sentinel stands for content: a prompt, a command, tool output, a path.
// It is a plain lower-case token on purpose, so only the key decides
// whether it is kept; free-text and structured forms are pushed as well.
const sentinel = "swsentinel5eed"

// leakKeys are the attribute keys runtimes and gateways were seen (or can
// be expected) to put content, commands, tool I/O, paths, URLs and
// decisions under. None may be stored with its value.
var leakKeys = []string{
	"command", "cmd", "bash_command", "stdout", "stderr", "result", "tool.result", "params", "parameters",
	"mcp_tool_args", "tool.call.input_json", "system_prompt", "instructions", "reasoning", "thinking",
	"summary", "title", "question", "answer", "diff", "patch", "old_string", "new_string", "transcript",
	"history", "request_body", "response_body", "payload", "path", "file", "url", "branch", "repo",
	"decision", "reason", "prompt", "response", "body", "error.message", "tool_input", "tool_output",
	"gen_ai.input.messages", "gen_ai.output.messages", "gen_ai.tool.call.arguments", "gen_ai.tool.call.result",
	"input.value", "output.value", "exception.message", "url.full", "process.command_args", "cwd",
	"file_path", "description", "message", "content", "arguments", "output",
	// Unknown keys: whatever their name, an unknown key is dropped.
	"x.custom_note", "acme.widget", "zz", "my_agent.scratch", "vendor.user.message.text",
	sentinel + "_key", "a.b.c.d.e.f",
}

// identityLeakKeys must never hold a person's raw identity.
var identityLeakKeys = []string{"user.email", "end_user", "user", "login", "github.copilot.user.login", "acme.owner.email", "team_alias"}

// leakValues are the value forms pushed under every key.
func leakValues() []string {
	return []string{
		sentinel,
		"please refactor " + sentinel + " and commit it",
		"/srv/work/" + sentinel + "/main.go",
		"https://git.example.test/org/" + sentinel + "?ref=main",
		`{"cmd":"` + sentinel + `","nested":{"x":"` + sentinel + `"}}`,
		"line one\n" + sentinel,
	}
}

func poisonMap(m pcommon.Map, round int) {
	vals := leakValues()
	for i, k := range leakKeys {
		m.PutStr(k, vals[(i+round)%len(vals)])
	}
	for _, k := range identityLeakKeys {
		m.PutStr(k, sentinel+"@example.org")
	}
	nested := m.PutEmptyMap("metadata")
	nested.PutStr("command", sentinel)
	nested.PutEmptyMap("deeper").PutStr("anything", sentinel)
	sl := m.PutEmptySlice("history_items")
	sl.AppendEmpty().SetStr(sentinel)
	sl.AppendEmpty().SetEmptyMap().PutStr("text", sentinel)
}

// poison wraps a sink and adds content under every leak key to every
// resource, span, span event, log record and metric data point it passes
// on, plus records whose names and bodies are content.
type poison struct{ next ingest.Sink }

func (p poison) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		rs := rss.At(i)
		poisonMap(rs.Resource().Attributes(), i)
		sss := rs.ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			spans := sss.At(j).Spans()
			n := spans.Len()
			for k := 0; k < n; k++ {
				sp := spans.At(k)
				poisonMap(sp.Attributes(), k)
				for e := 0; e < sp.Events().Len(); e++ {
					poisonMap(sp.Events().At(e).Attributes(), e)
				}
				ev := sp.Events().AppendEmpty()
				ev.SetName("user said " + sentinel + " to the agent")
				poisonMap(ev.Attributes(), k+1)
				if k == 0 {
					extra := spans.AppendEmpty()
					sp.CopyTo(extra)
					extra.SetSpanID(pcommon.SpanID{0xfe, byte(i), byte(j), 1, 2, 3, 4, 5})
					extra.SetName("please refactor " + sentinel + " in the repo now")
				}
			}
		}
	}
	return p.next.ConsumeTraces(ctx, td)
}

func (p poison) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	rls := ld.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		rl := rls.At(i)
		poisonMap(rl.Resource().Attributes(), i)
		sls := rl.ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				poisonMap(lrs.At(k).Attributes(), k)
			}
			for _, body := range []string{"user asked: " + sentinel + " please", sentinel, sentinel + ".tool_decision", "x." + sentinel} {
				lr := lrs.AppendEmpty()
				lr.Body().SetStr(body)
				lr.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(1_700_000_000, 0)))
				poisonMap(lr.Attributes(), k(body))
			}
			lr := lrs.AppendEmpty()
			lr.SetEventName("the user typed " + sentinel + " into the prompt box")
			lr.Body().SetEmptyMap().PutStr("prompt", sentinel)
			lr.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(1_700_000_000, 0)))
		}
	}
	return p.next.ConsumeLogs(ctx, ld)
}

func k(s string) int { return len(s) }

func (p poison) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	rms := md.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		poisonMap(rms.At(i).Resource().Attributes(), i)
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for x := 0; x < ms.Len(); x++ {
				m := ms.At(x)
				switch m.Type() {
				case pmetric.MetricTypeSum:
					for d := 0; d < m.Sum().DataPoints().Len(); d++ {
						poisonMap(m.Sum().DataPoints().At(d).Attributes(), d)
					}
				case pmetric.MetricTypeGauge:
					for d := 0; d < m.Gauge().DataPoints().Len(); d++ {
						poisonMap(m.Gauge().DataPoints().At(d).Attributes(), d)
					}
				case pmetric.MetricTypeHistogram:
					for d := 0; d < m.Histogram().DataPoints().Len(); d++ {
						poisonMap(m.Histogram().DataPoints().At(d).Attributes(), d)
					}
				}
			}
		}
	}
	return p.next.ConsumeMetrics(ctx, md)
}

// syntheticRuntimes are service names with no capture under testdata/otlp
// (or whose mapper is the generic one): every signal is synthesised.
var syntheticRuntimes = []string{
	"claude-code", "codex", "gemini-cli", "github-copilot", "agy", "litellm", "vllm", "ligus",
	model.RuntimeWrap, "my-agent",
}

func syntheticPayloads(svc string) (ptrace.Traces, plog.Logs, pmetric.Metrics) {
	t0 := pcommon.NewTimestampFromTime(time.Unix(1_700_000_000, 0))
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", svc)
	for i, name := range []string{"invoke_agent main", "chat model-x", "execute_tool Bash", "POST /v1/chat/completions"} {
		sp := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		sp.SetName(name)
		sp.SetTraceID(pcommon.TraceID{0x5e, byte(len(svc)), byte(i), 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13})
		sp.SetSpanID(pcommon.SpanID{0x5e, byte(len(svc)), byte(i), 1, 2, 3, 4, 5})
		sp.SetStartTimestamp(t0)
		sp.SetEndTimestamp(t0 + 1e9)
		sp.Attributes().PutStr("gen_ai.conversation.id", "sess-"+svc)
		sp.Attributes().PutStr("session.id", "sess-"+svc)
		sp.Attributes().PutStr("gen_ai.operation.name", strings.Fields(name)[0])
		sp.Events().AppendEmpty().SetName("gen_ai.choice")
	}
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("service.name", svc)
	lrs := rl.ScopeLogs().AppendEmpty().LogRecords()
	for _, n := range []string{"claude_code.tool_result", "codex.tool_result", "gemini_cli.tool_call", "github.copilot.user.message", "swarmwatch.run.exited"} {
		lr := lrs.AppendEmpty()
		lr.SetEventName(n)
		lr.SetTimestamp(t0)
		lr.Attributes().PutStr("session.id", "sess-"+svc)
	}
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", svc)
	ms := rm.ScopeMetrics().AppendEmpty().Metrics()
	sum := ms.AppendEmpty()
	sum.SetName("claude_code.token.usage")
	dp := sum.SetEmptySum().DataPoints().AppendEmpty()
	dp.SetTimestamp(t0)
	dp.SetIntValue(3)
	dp.Attributes().PutStr("model", "model-x")
	dp.Attributes().PutStr("type", "input")
	g := ms.AppendEmpty()
	g.SetName("vllm:num_requests_running")
	gp := g.SetEmptyGauge().DataPoints().AppendEmpty()
	gp.SetTimestamp(t0)
	gp.SetDoubleValue(1)
	h := ms.AppendEmpty()
	h.SetName("gen_ai.client.operation.duration")
	hp := h.SetEmptyHistogram().DataPoints().AppendEmpty()
	hp.SetTimestamp(t0)
	hp.SetCount(2)
	hp.SetSum(1.5)
	return td, ld, md
}

// promLeak is a Prometheus exposition (an inference server or a LiteLLM
// gateway) whose labels carry content and identities.
func promLeak() string {
	var b strings.Builder
	b.WriteString("# TYPE litellm_spend_metric counter\n")
	labels := []string{`model="model-x"`}
	for i, k := range leakKeys {
		k = strings.NewReplacer(".", "_", "-", "_").Replace(k)
		if k == "" || (k[0] >= '0' && k[0] <= '9') {
			continue
		}
		labels = append(labels, fmt.Sprintf("%s=%q", k, leakValues()[i%2]))
	}
	for _, k := range []string{"end_user", "user", "team_alias", "api_key_alias", "user_email"} {
		labels = append(labels, fmt.Sprintf("%s=%q", k, sentinel+"@example.org"))
	}
	fmt.Fprintf(&b, "litellm_spend_metric_total{%s} 1\n", strings.Join(labels, ","))
	return b.String()
}

// grepFile fails if the database file, its WAL or shared memory contain
// needle anywhere: live rows, indexes, rollups, free pages.
func grepFile(t *testing.T, path, needle string) {
	t.Helper()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if i := bytes.Index(b, []byte(needle)); i >= 0 {
			lo, hi := max(0, i-80), min(len(b), i+80)
			t.Errorf("%s contains %q near %q", filepath.Base(p), needle, b[lo:hi])
		}
	}
}

// TestNoContentReachesTheDatabaseFile is the privacy regression test: it
// pushes content under every key seen to leak (and under unknown and
// nested keys, as metric labels, as span and event names and as log
// bodies) through every runtime's fixtures and synthetic payloads, the
// Prometheus scrape path and the Ligus exporter, rolls metrics up, and
// then greps the raw SQLite file for the sentinel.
func TestNoContentReachesTheDatabaseFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "swarmwatch.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	pol := redact.Policy{Salt: "privacy-test"}
	pl := pipeline.New(st, pol, nil)
	sink := poison{next: pl}

	// Every captured runtime fixture.
	files, err := filepath.Glob(testfixtures.Path("otlp", "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("fixtures: %v %d", err, len(files))
	}
	for _, f := range files {
		if err := ingest.ReplayFile(ctx, f, sink); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
	}
	// Every runtime's mapper, with synthetic payloads.
	for _, svc := range syntheticRuntimes {
		td, ld, md := syntheticPayloads(svc)
		if err := sink.ConsumeTraces(ctx, td); err != nil {
			t.Fatal(svc, err)
		}
		if err := sink.ConsumeLogs(ctx, ld); err != nil {
			t.Fatal(svc, err)
		}
		if err := sink.ConsumeMetrics(ctx, md); err != nil {
			t.Fatal(svc, err)
		}
	}
	// Prometheus scrapes: the vLLM fixtures and a LiteLLM-style gateway.
	vllm, _ := filepath.Glob(testfixtures.Path("vllm", "*.prom"))
	for _, f := range vllm {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		pts, err := scrape.Parse(strings.NewReader(string(b)+promLeak()), "vllm", "gpu-desk", time.Unix(1_700_000_000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if err := pl.Write(ctx, model.Batch{Metrics: pts}); err != nil {
			t.Fatal(err)
		}
	}
	pts, err := scrape.Parse(strings.NewReader(promLeak()), "prometheus", "gw", time.Unix(1_700_000_100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := pl.Write(ctx, model.Batch{Metrics: pts}); err != nil {
		t.Fatal(err)
	}
	// The Ligus exporter, with content added to every fact.
	facts := poisonFacts(t)
	x := &ligus.Exporter{Source: &ligus.FileSource{Path: facts}, Out: pl, Store: st, Runs: st,
		Mapper: ligus.NewMapper(ligus.MapperConfig{HashKey: ligus.IdentKey("privacy-test")}),
		Now:    func() time.Time { return time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC) }}
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	// Roll everything up (hourly rollups are kept for good).
	for _, res := range []time.Duration{time.Minute, time.Hour} {
		if _, err := st.RollupMetrics(ctx, res, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := st.DB().QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM spans) + (SELECT COUNT(*) FROM events) + (SELECT COUNT(*) FROM metric_rollups)`).Scan(&n); err != nil || n < 100 {
		t.Fatalf("too little was stored for the test to mean anything: %d %v", n, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	grepFile(t, path, sentinel)
}

// poisonFacts copies the Ligus fixture exports, adding content under every
// leak key to each fact's attributes.
func poisonFacts(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	for _, name := range []string{"facts-export-1.jsonl", "facts-export-2.jsonl"} {
		b, err := os.ReadFile(testfixtures.Path("ligus", name))
		if err != nil {
			t.Fatal(err)
		}
		var add strings.Builder
		for _, k := range leakKeys {
			fmt.Fprintf(&add, "%q:%q,", k, sentinel)
		}
		for _, line := range bytes.Split(b, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			out.Write(bytes.Replace(line, []byte(`"attributes":{`), []byte(`"attributes":{`+add.String()), 1))
			out.WriteByte('\n')
		}
	}
	p := filepath.Join(t.TempDir(), "facts.jsonl")
	if err := os.WriteFile(p, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
