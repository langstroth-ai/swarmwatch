package hostattr_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// OTLP in through the receiver with serve's hook, out as stored runs: each
// run's host and the rule that named it.
func TestReceiverToStoredRuns(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)
	c := cfg(t)
	r := ingest.New(ingest.Config{HTTPAddr: "127.0.0.1:0", Tokens: map[string]string{"macbook": "m-tok", "ci": "c-tok"},
		Resource: c.Stamp}, p, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Shutdown(ctx) })
	url := r.Addrs()[0]

	send := func(token, session string, res map[string]string) {
		td := ptrace.NewTraces()
		rs := td.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("service.name", "swarmwatch-e2e")
		for k, v := range res {
			rs.Resource().Attributes().PutStr(k, v)
		}
		sp := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		sp.SetTraceID(pcommon.TraceID([16]byte{byte(len(session)), session[0], session[len(session)-1], 1}))
		sp.SetSpanID(pcommon.SpanID{1})
		sp.SetName("invoke_agent e2e")
		now := time.Now()
		sp.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
		sp.SetEndTimestamp(pcommon.NewTimestampFromTime(now.Add(time.Second)))
		sp.Attributes().PutStr("gen_ai.operation.name", "invoke_agent")
		sp.Attributes().PutStr("gen_ai.conversation.id", session)
		sp.Attributes().PutStr("gen_ai.agent.name", "e2e")
		body, _ := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
		req, _ := http.NewRequest(http.MethodPost, url+"/v1/traces", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/x-protobuf")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", session, resp.StatusCode)
		}
	}
	send("m-tok", "sess-env", map[string]string{hostattr.AttrChosen: "studio", hostattr.AttrOTel: "MacBook-Air-3"})
	send("m-tok", "sess-os", map[string]string{hostattr.AttrOTel: "MacBook-Air-3"})
	send("c-tok", "sess-ci", nil)
	send("c-tok", "sess-forged", map[string]string{hostattr.AttrSource: "alias"})
	if err := p.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListRuns(ctx, store.RunFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range runs {
		got[r.SessionID] = r.Host + "/" + r.HostSource
	}
	want := map[string]string{
		"sess-env":    "studio/sender",                      // the chosen name beats the runtime's host.name
		"sess-os":     "work-laptop/alias",                  // the OS hostname, renamed by alias
		"sess-ci":     "ci-runner/" + model.HostSourceToken, // no name: the token's host
		"sess-forged": "ci-runner/token",                    // a sender cannot claim a source
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
}
