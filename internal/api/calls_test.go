package api_test

import (
	"context"
	"encoding/hex"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

func traceID(s string) pcommon.TraceID {
	var t pcommon.TraceID
	b, _ := hex.DecodeString(s)
	copy(t[:], b)
	return t
}

func spanID(s string) pcommon.SpanID {
	var t pcommon.SpanID
	b, _ := hex.DecodeString(s)
	copy(t[:], b)
	return t
}

// gatewaySpan adds one proxied request as a gateway exports it (GenAI
// conventions plus gateway attributes; no session).
func gatewaySpan(ss ptrace.ScopeSpans, trace, id, parent string, at time.Time, attrs map[string]any) {
	sp := ss.Spans().AppendEmpty()
	sp.SetTraceID(traceID(trace))
	sp.SetSpanID(spanID(id))
	if parent != "" {
		sp.SetParentSpanID(spanID(parent))
	}
	sp.SetName("chat")
	sp.SetKind(ptrace.SpanKindServer)
	sp.SetStartTimestamp(pcommon.NewTimestampFromTime(at))
	sp.SetEndTimestamp(pcommon.NewTimestampFromTime(at.Add(2 * time.Second)))
	_ = sp.Attributes().FromRaw(attrs)
}

const (
	traceA = "0af7651916cd43dd8448eb211c80319c"
	traceB = "1bf7651916cd43dd8448eb211c80319d"
	chatA  = "b7ad6b7169203331"
)

func callsServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-10 * time.Minute)

	// An agent turn whose model call (span chatA, trace A) went through the gateway.
	agent := model.Batch{Spans: []model.Span{
		{TraceID: traceA, SpanID: "a0a0a0a0a0a0a0a0", Name: "invoke_agent", Kind: model.KindInvokeAgent, Runtime: "codex",
			SessionID: "s1", Start: at, End: at.Add(10 * time.Second), Outcome: model.OutcomeSuccess,
			Attributes: map[string]string{"host.name": "home-server"}},
		{TraceID: traceA, SpanID: chatA, ParentSpanID: "a0a0a0a0a0a0a0a0", Name: "chat", Kind: model.KindChat, Runtime: "codex",
			SessionID: "s1", Model: "gpt-oss-20b", Start: at.Add(time.Second), End: at.Add(5 * time.Second),
			Attributes: map[string]string{"host.name": "home-server"}},
	}}
	if err := p.Write(ctx, agent); err != nil {
		t.Fatal(err)
	}

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	_ = rs.Resource().Attributes().FromRaw(map[string]any{"service.name": "rdnagw", "host.name": "gpu-desktop"})
	ss := rs.ScopeSpans().AppendEmpty()
	gatewaySpan(ss, traceA, "c0c0c0c0c0c0c0c0", chatA, at.Add(1100*time.Millisecond), map[string]any{
		"gen_ai.operation.name": "chat", "gen_ai.request.model": "gpt-oss-20b", "gen_ai.response.model": "gpt-oss-20b",
		"gen_ai.usage.input_tokens": int64(1200), "gen_ai.usage.output_tokens": int64(80),
		"gen_ai.server.time_to_first_token": 0.21, "server.address": "gpu-desktop-worker",
		"rdnagw.route": "chat", "rdnagw.matched_blocks": int64(3), "rdnagw.retries": int64(1), "rdnagw.outcome": "ok",
		// Content a gateway must not send, dropped on ingest anyway.
		"gen_ai.input.messages": `[{"role":"user","content":"secret plan"}]`,
	})
	gatewaySpan(ss, traceB, "d0d0d0d0d0d0d0d0", "", at.Add(time.Minute), map[string]any{
		"gen_ai.operation.name": "rerank", "server.address": "edge-rerank", "rdnagw.route": "rerank", "rdnagw.outcome": "upstream_error",
	})
	ss.Spans().At(1).Status().SetCode(ptrace.StatusCodeError)
	// Codex's own session-less bookkeeping is not a gateway call.
	cx := td.ResourceSpans().AppendEmpty()
	_ = cx.Resource().Attributes().FromRaw(map[string]any{"service.name": "codex_exec"})
	gatewaySpan(cx.ScopeSpans().AppendEmpty(), traceB, "e0e0e0e0e0e0e0e0", "", at, map[string]any{"gen_ai.operation.name": "chat"})
	if err := p.ConsumeTraces(ctx, td); err != nil {
		t.Fatal(err)
	}

	eps := api.EndpointCatalog([]scrape.Target{
		{Name: "gpu-desk", URL: "http://10.0.0.7:8080/metrics", Profile: "llamacpp", Host: "gpu-desktop", Aliases: []string{"gpu-desktop-worker"}},
	}, "self")
	srv := httptest.NewServer((&api.Server{Store: st, Version: "test", Endpoints: eps}).Handler())
	t.Cleanup(srv.Close)
	var list struct{ Runs []store.RunSummary }
	if code := get(t, srv, "/api/v1/runs?roots=1", &list); code != 200 || len(list.Runs) != 1 {
		t.Fatalf("gateway calls must not become runs: %d %+v", code, list.Runs)
	}
	return srv, list.Runs[0].ID
}

func TestInferenceViewShowsGatewayCalls(t *testing.T) {
	srv, _ := callsServer(t)
	var inf api.InferenceView
	if code := get(t, srv, "/api/v1/inference?window=1h", &inf); code != 200 {
		t.Fatalf("inference: %d", code)
	}
	by := map[string]api.EndpointView{}
	for _, e := range inf.Endpoints {
		by[e.Endpoint] = e
	}
	if len(inf.Endpoints) != 2 {
		t.Fatalf("endpoints: %+v", inf.Endpoints)
	}
	// The worker maps to the scrape target through its alias.
	desk := by["gpu-desk"].Calls
	if desk == nil || desk.Calls != 1 || desk.Failed != 0 || desk.InputTokens != 1200 || desk.OutputTokens != 80 ||
		desk.TTFT.N != 1 || desk.TTFT.P50 != 210 || len(desk.Routes) != 1 || desk.Routes[0].Name != "chat" ||
		desk.Outcomes[0].Name != "ok" || desk.Gateways[0] != "rdnagw" || desk.Workers[0] != "gpu-desktop-worker" {
		t.Fatalf("gpu-desk calls: %+v", desk)
	}
	c := desk.Recent[0]
	if c.Worker != "gpu-desktop-worker" || c.Endpoint != "gpu-desk" || c.Host != "gpu-desktop" || c.GatewayHost != "gpu-desktop" ||
		c.Retries != 1 || c.MatchedBlocks != 3 || c.Model != "gpt-oss-20b" || c.Operation != "chat" {
		t.Errorf("call: %+v", c)
	}
	// An unmapped worker is listed under its own name.
	rr := by["edge-rerank"]
	if rr.Profile != "gateway" || rr.Calls == nil || rr.Calls.Calls != 1 || rr.Calls.Failed != 1 || rr.Calls.Recent[0].Operation != "rerank" {
		t.Errorf("edge-rerank: %+v", rr)
	}
}

func TestRunInferenceLinksTheServedCall(t *testing.T) {
	srv, runID := callsServer(t)
	var resp struct{ Calls []api.InferenceCall }
	if code := get(t, srv, "/api/v1/runs/"+runID+"/inference", &resp); code != 200 || len(resp.Calls) != 1 {
		t.Fatalf("run inference: %d %+v", code, resp.Calls)
	}
	if c := resp.Calls[0]; c.ForSpanID != chatA || c.Worker != "gpu-desktop-worker" || c.Gateway != "rdnagw" {
		t.Errorf("call: %+v", c)
	}
	if code := get(t, srv, "/api/v1/runs/nope/inference", nil); code != 404 {
		t.Errorf("missing run: %d", code)
	}
}

func TestHostsListGateways(t *testing.T) {
	srv, _ := callsServer(t)
	var resp struct{ Hosts []api.HostView }
	if code := get(t, srv, "/api/v1/hosts", &resp); code != 200 {
		t.Fatalf("hosts: %d", code)
	}
	for _, h := range resp.Hosts {
		if h.Host == "gpu-desktop" {
			if len(h.Gateways) != 1 || h.Gateways[0] != "rdnagw" || len(h.Endpoints) != 1 || h.Endpoints[0] != "gpu-desk" {
				t.Errorf("gateway host: %+v", h)
			}
			return
		}
	}
	t.Errorf("no gateway host in %+v", resp.Hosts)
}

func TestLinkCallsByTimeWhenNoParent(t *testing.T) {
	at := time.Now()
	spans := []model.Span{
		{TraceID: "t", SpanID: "c1", Kind: model.KindChat, Start: at, End: at.Add(2 * time.Second)},
		{TraceID: "t", SpanID: "c2", Kind: model.KindChat, Start: at.Add(5 * time.Second), End: at.Add(9 * time.Second)},
		{TraceID: "t", SpanID: "h1", ParentSpanID: "c2", Kind: model.KindOther, Start: at.Add(5 * time.Second), End: at.Add(8 * time.Second)},
	}
	calls := api.LinkCalls(spans, []api.InferenceCall{
		{TraceID: "t", SpanID: "g1", ParentSpanID: "elsewhere", Start: at.Add(5100 * time.Millisecond)},
		{TraceID: "t", SpanID: "g2", Start: at.Add(30 * time.Second)},
		{TraceID: "t", SpanID: "g3", ParentSpanID: "c1", Start: at.Add(time.Hour)},
		{TraceID: "t", SpanID: "g4", ParentSpanID: "h1", Start: at.Add(time.Hour)}, // under the HTTP span inside c2
	})
	if calls[0].ForSpanID != "c2" || calls[1].ForSpanID != "" || calls[2].ForSpanID != "c1" || calls[3].ForSpanID != "c2" {
		t.Errorf("links: %+v", calls)
	}
}
