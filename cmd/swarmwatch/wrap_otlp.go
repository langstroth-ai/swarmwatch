package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
)

// wrapExporter sends the records wrap itself produces (the exit record of
// every wrapped command, and agy's spans) over OTLP/HTTP protobuf to the
// -http endpoint. It authenticates like the runtimes do: the ingest token
// from SWARMWATCH_INGEST_TOKEN(_FILE), else OTEL_EXPORTER_OTLP_HEADERS; a
// private CA comes from OTEL_EXPORTER_OTLP_CERTIFICATE. Failures never
// change the wrapped command's outcome: the first one is reported once on
// stderr and the rest are dropped.
type wrapExporter struct {
	endpoint string
	headers  map[string]string
	client   *http.Client
	stderr   io.Writer

	mu     sync.Mutex
	warned bool
}

const wrapExportTimeout = 3 * time.Second

func newWrapExporter(endpoint string, env []string, stderr io.Writer) *wrapExporter {
	e := &wrapExporter{endpoint: strings.TrimRight(endpoint, "/"), headers: map[string]string{}, stderr: stderr}
	m := envMap(env)
	for _, kv := range strings.Split(m["OTEL_EXPORTER_OTLP_HEADERS"], ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok || k == "" {
			continue
		}
		if dv, err := url.QueryUnescape(v); err == nil {
			v = dv
		}
		e.headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	if tok, err := ingestToken(); err == nil && tok != "" {
		for k := range e.headers {
			if strings.EqualFold(k, "authorization") {
				delete(e.headers, k)
			}
		}
		e.headers["Authorization"] = "Bearer " + tok
	}
	c, err := newHTTPClient(wrapExportTimeout, m["OTEL_EXPORTER_OTLP_CERTIFICATE"])
	if err != nil {
		e.warn(err)
		c = &http.Client{Timeout: wrapExportTimeout, CheckRedirect: noRedirects}
	}
	e.client = c
	return e
}

// envMap turns KEY=VALUE pairs into a map (the last value wins).
func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func (e *wrapExporter) warn(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.warned || e.stderr == nil {
		return
	}
	e.warned = true
	fmt.Fprintf(e.stderr, "swarmwatch wrap: telemetry not sent to %s: %v\n", e.endpoint, err)
}

func (e *wrapExporter) post(ctx context.Context, path string, body []byte) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wrapExportTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint+path, bytes.NewReader(body))
	if err != nil {
		e.warn(err)
		return
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	for k, v := range e.headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.warn(err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		hint := ""
		if resp.StatusCode == http.StatusUnauthorized {
			hint = " (set SWARMWATCH_INGEST_TOKEN or OTEL_EXPORTER_OTLP_HEADERS)"
		}
		e.warn(fmt.Errorf("HTTP %d%s", resp.StatusCode, hint))
	}
}

func (e *wrapExporter) traces(ctx context.Context, td ptrace.Traces) {
	if td.SpanCount() == 0 {
		return
	}
	b, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	if err != nil {
		e.warn(err)
		return
	}
	e.post(ctx, "/v1/traces", b)
}

func (e *wrapExporter) logs(ctx context.Context, ld plog.Logs) {
	b, err := plogotlp.NewExportRequestFromLogs(ld).MarshalProto()
	if err != nil {
		e.warn(err)
		return
	}
	e.post(ctx, "/v1/logs", b)
}

// resourceAttrs parses OTEL_RESOURCE_ATTRIBUTES (k=v,k=v; values may be
// percent-encoded) from env.
func resourceAttrs(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(envMap(env)[envResourceAttrs], ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok || k == "" {
			continue
		}
		if dv, err := url.QueryUnescape(v); err == nil {
			v = dv
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}

// processExit is how the wrapped command ended.
type processExit struct {
	code   int    // exit status; -1 when a signal ended it
	signal string // e.g. SIGKILL
}

func exitOf(err error) (processExit, bool) {
	if err == nil {
		return processExit{}, true
	}
	var ee interface {
		ExitCode() int
		Sys() any
	}
	if !errors.As(err, &ee) {
		return processExit{}, false
	}
	x := processExit{code: ee.ExitCode()}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		x.signal = signalName(ws.Signal())
	}
	return x, true
}

func signalName(s syscall.Signal) string {
	switch s {
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGQUIT:
		return "SIGQUIT"
	case syscall.SIGABRT:
		return "SIGABRT"
	case syscall.SIGSEGV:
		return "SIGSEGV"
	case syscall.SIGPIPE:
		return "SIGPIPE"
	}
	return "SIG" + strconv.Itoa(int(s))
}

// exitLogs is the swarmwatch.run.exited record for one wrapped process
// (rungraph/exit.go). It carries ids, the exit status and timing only.
func exitLogs(runID, parentRunID, runtime string, start, end time.Time, x processExit) plog.Logs {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("service.name", model.RuntimeWrap)
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName("swarmwatch-wrap")
	lr := sl.LogRecords().AppendEmpty()
	lr.SetEventName(rungraph.EventRunExited)
	lr.Body().SetStr(rungraph.EventRunExited)
	lr.SetTimestamp(pcommon.NewTimestampFromTime(end))
	lr.SetObservedTimestamp(pcommon.NewTimestampFromTime(end))
	a := lr.Attributes()
	a.PutStr("session.id", runID)
	a.PutStr(attrRunID, runID)
	if parentRunID != "" && parentRunID != runID {
		a.PutStr(attrRunParentID, parentRunID)
	}
	if runtime == "" {
		runtime = "none"
	}
	a.PutStr(rungraph.AttrWrapRT, runtime)
	if x.signal != "" {
		a.PutStr(rungraph.AttrExitSignal, x.signal)
	} else {
		a.PutInt(rungraph.AttrExitCode, int64(x.code))
	}
	a.PutInt("swarmwatch.run.duration_ms", end.Sub(start).Milliseconds())
	if x.signal != "" || x.code != 0 {
		lr.SetSeverityNumber(plog.SeverityNumberError)
	} else {
		lr.SetSeverityNumber(plog.SeverityNumberInfo)
	}
	return ld
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func newTraceID() pcommon.TraceID {
	var id pcommon.TraceID
	copy(id[:], randomBytes(16))
	return id
}

func newSpanID() pcommon.SpanID {
	var id pcommon.SpanID
	copy(id[:], randomBytes(8))
	return id
}

// wrapStderr is where wrap reports its own problems (tests swap it).
var wrapStderr io.Writer = os.Stderr
