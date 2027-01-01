package redact_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// writeAndGrep runs b through the full pipeline into a fresh SQLite store
// and fails if any text column of any table contains a needle.
func writeAndGrep(t *testing.T, b model.Batch, needles ...string) *sqlite.Store {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := pipeline.New(st, redact.Policy{Salt: "test"}, nil).Write(ctx, b); err != nil {
		t.Fatal(err)
	}
	grepDB(t, st.DB(), needles...)
	return st
}

func grepDB(t *testing.T, db *sql.DB, needles ...string) {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	for _, tbl := range tables {
		r, err := db.Query(`SELECT * FROM ` + tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := r.Columns()
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				s, _ := v.(string)
				if b, ok := v.([]byte); ok {
					s = string(b)
				}
				for _, n := range needles {
					if strings.Contains(s, n) {
						t.Errorf("%s.%s contains %q", tbl, cols[i], n)
					}
				}
			}
		}
		r.Close()
	}
}

// Pseudonymous user ids (Claude Code user.id, Copilot enduser.pseudo.id)
// never reach the store raw.
func TestPseudonymousIDsNeverStored(t *testing.T) {
	const ccUser = "d9e4d38c670bacfbbcd619aa3660cad557e1a56bb1260f556aa48a758211208d"
	const pseudo = "a840365132496cf22fd78d268acd147f"
	now := time.Unix(1_000, 0)
	b := model.Batch{
		Spans: []model.Span{
			{TraceID: "t1", SpanID: "s1", Name: "claude_code.interaction", Kind: model.KindInvokeAgent, Runtime: model.RuntimeClaudeCode,
				SessionID: "sess-cc", Start: now, End: now, Attributes: map[string]string{"user.id": ccUser}},
			{TraceID: "t2", SpanID: "s2", Name: "invoke_agent", Kind: model.KindInvokeAgent, Runtime: model.RuntimeCopilotCLI,
				SessionID: "sess-cp", Start: now, End: now, Attributes: map[string]string{"enduser.pseudo.id": pseudo}},
		},
		Events: []model.Event{{Name: "claude_code.user_prompt", Runtime: model.RuntimeClaudeCode, Time: now, SessionID: "sess-cc",
			Attributes: map[string]string{"user.id": ccUser}}},
		Metrics: []model.MetricPoint{{Name: "claude_code.cost.usage", Runtime: model.RuntimeClaudeCode, Time: now, Value: 1,
			Labels: map[string]string{"user.id": ccUser}}},
	}
	writeAndGrep(t, b, ccUser, pseudo)
}

// Generic OTel GenAI instrumentations (OpenLLMetry/Traceloop,
// OpenInference), default process/host resource detectors and exception
// events carry content and paths under keys no runtime mapper names. None
// of it may reach the store, on spans, events or metric labels.
func TestGenericContentKeysNeverStored(t *testing.T) {
	now := time.Unix(1_000, 0)
	long := "canary-long-" + strings.Repeat("free text prompt ", 64)
	leaky := map[string]string{
		"gen_ai.prompt.0.content":               "canary-openllmetry-prompt",
		"gen_ai.completion.0.content":           "canary-openllmetry-completion",
		"traceloop.entity.input":                "canary-traceloop-in",
		"traceloop.entity.output":               "canary-traceloop-out",
		"llm.prompts":                           "canary-llm-prompts",
		"input.value":                           "canary-openinference-in",
		"output.value":                          "canary-openinference-out",
		"llm.input_messages.0.message.content":  "canary-oi-msg-in",
		"llm.output_messages.0.message.content": "canary-oi-msg-out",
		"gen_ai.tool.description":               "canary-tool-desc",
		"gen_ai.tool.definitions":               "canary-tool-defs",
		"exception.message":                     "canary-exception-msg",
		"exception.stacktrace":                  "canary-exception-stack",
		"db.statement":                          "canary-db-statement",
		"db.query.text":                         "canary-db-query",
		"url.full":                              "https://example.test/canary-url-full",
		"url.query":                             "q=canary-url-query",
		"process.command_args":                  `["python","agent.py","--task","canary-cmd-args"]`,
		"process.command":                       "canary-process-command",
		"process.owner":                         "canary-process-owner",
		"cwd":                                   "/home/canary-cwd/project",
		"code.file.path":                        "/home/canary-code-file/x.go",
		"workspace.host_paths":                  "/home/canary-host-paths",
		"request_text":                          "canary-gemini-request-text",
		"some.vendor.unknown_field":             long,
	}
	needles := []string{"canary-"}
	clone := func() map[string]string {
		m := make(map[string]string, len(leaky))
		for k, v := range leaky {
			m[k] = v
		}
		return m
	}
	b := model.Batch{
		Spans: []model.Span{{TraceID: "t1", SpanID: "s1", Name: "chat", Kind: model.KindChat, Runtime: "my-agent",
			SessionID: "sess", Start: now, End: now, Attributes: clone()}},
		Events: []model.Event{{Name: "exception", Runtime: "my-agent", Time: now, SessionID: "sess", Attributes: clone()}},
		Metrics: []model.MetricPoint{{Name: "gen_ai.client.token.usage", Runtime: "my-agent", Time: now, Value: 1,
			Labels: clone()}},
	}
	writeAndGrep(t, b, needles...)
}

// Bypasses of the key lists: key case, nested maps and arrays (flattened
// to JSON by normalize), credentials under keys no list names, and secret
// shaped values (API keys, bearer tokens, credentials in URLs) under
// innocuous keys. None may reach the store.
func TestSecretsAndBypassesNeverStored(t *testing.T) {
	now := time.Unix(1_000, 0)
	leaky := map[string]string{
		"Prompt":                            "canary-case-prompt",
		"GEN_AI.INPUT.MESSAGES":             "canary-case-messages",
		"vendor.request.Content":            "canary-case-leaf",
		"llm.request":                       `{"messages":[{"role":"user","content":"canary-nested-map"}]}`,
		"vendor.history":                    `[{"text":"canary-nested-array"}]`,
		"http.request.header.authorization": `["Bearer canary-auth-header"]`,
		"api_key":                           "canary-api-key-value",
		"vendor.password":                   "canary-password",
		"x.secret":                          "canary-secret",
		"cookie":                            "session=canary-cookie",
		"http.url":                          "https://user:canary-url-creds@example.test/p",
		"provider.key_hint":                 "sk-ant-api03-canaryAAAAAAAAAAAAAAAAAAAAAAAA",
		"note":                              "ghp_canaryAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"aws.hint":                          "AKIACANARYAAAAAAAAAA",
		"retry.reason":                      "Authorization: Bearer eyJcanaryAAAAAAAAAAAA.eyJAAAAAAAA.sigAAAA",
	}
	needles := []string{"canary", "CANARY"}
	clone := func() map[string]string {
		m := make(map[string]string, len(leaky))
		for k, v := range leaky {
			m[k] = v
		}
		return m
	}
	b := model.Batch{
		Spans: []model.Span{{TraceID: "t1", SpanID: "s1", Name: "chat", Kind: model.KindChat, Runtime: "my-agent",
			SessionID: "sess", Start: now, End: now, Attributes: clone()}},
		Events: []model.Event{{Name: "api_request", Runtime: "my-agent", Time: now, SessionID: "sess", Attributes: clone()}},
		Metrics: []model.MetricPoint{{Name: "gen_ai.client.token.usage", Runtime: "my-agent", Time: now, Value: 1,
			Labels: clone()}},
	}
	writeAndGrep(t, b, needles...)
}

// Record names and ids are source-provided strings too: a secret-shaped
// value or free text there must not reach the store either.
func TestSecretShapedNamesNeverStored(t *testing.T) {
	now := time.Unix(1_000, 0)
	sec := "sk-ant-api03-canaryAAAAAAAAAAAAAAAAAAAAAAAA"
	long := "canary-long-" + strings.Repeat("free text prompt ", 64)
	b := model.Batch{
		Spans: []model.Span{{TraceID: "t1", SpanID: "s1", Name: "chat " + sec, Kind: model.KindChat, Runtime: "my-agent",
			SessionID: "sess", AgentName: long, ToolName: "Bearer canaryAAAAAAAAAAAA", Model: sec, Start: now, End: now}},
		Events:  []model.Event{{Name: long, Runtime: "my-agent", Time: now, SessionID: "sess", Model: sec}},
		Metrics: []model.MetricPoint{{Name: "x." + sec, Runtime: "my-agent", Time: now, Value: 1}},
	}
	writeAndGrep(t, b, "canary")
}
