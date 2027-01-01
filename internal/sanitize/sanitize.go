// Package sanitize scrubs captured OTLP so it can be committed as a test
// fixture. It is a developer tool, separate from the runtime redaction in
// internal/redact (which decides what the store keeps):
//
//   - content attributes (prompts, responses, messages) become "<REDACTED>";
//   - identity attributes (emails, account and org ids) are dropped;
//   - every id-looking string (UUIDs, request/message/tool-use ids, long hex)
//     is replaced by a deterministic fake, so joins between records survive;
//   - home directories in paths become "~" and working directories
//     "<PATH>";
//   - structured API error envelopes keep only their type, status and code.
//
// The same Sanitizer instance must be used for all files of one capture, so
// that ids map consistently across them.
package sanitize

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/redact"
)

// Redacted is the placeholder for content values.
const Redacted = "<REDACTED>"

// contentKeys hold free text authored by a person or a model.
var contentKeys = map[string]bool{
	"prompt": true, "prompt_text": true, "user_prompt": true, "response": true,
	"gen_ai.input.messages": true, "gen_ai.output.messages": true,
	"gen_ai.system_instructions": true, "gen_ai.prompt": true, "gen_ai.completion": true,
	"gen_ai.tool.call.arguments": true, "gen_ai.tool.call.result": true,
	"tool_input": true, "tool_output": true, "tool.output": true, "error.message": true,
}

// errorKeys hold API error text. A JSON error envelope keeps its machine
// fields (type, status, code) so error mappers stay testable; anything else
// is content.
var errorKeys = map[string]bool{"error.message": true, "error": true}

// pathKeys hold a working directory or file path; the value is replaced.
var pathKeys = map[string]bool{
	"cwd": true, "file_path": true, "file.path": true, "process.command_line": true,
	"process.executable.path": true, "workspace.host_paths": true,
}

// homePattern matches a home directory prefix on macOS, Linux or Windows.
var homePattern = regexp.MustCompile(`(?:/Users|/home)/[^/\s"']+|[A-Za-z]:\\Users\\[^\\\s"']+`)

// identityKeys identify a person, machine or account; they are removed
// outright. Pseudonymous ids (Claude Code user.id, Copilot
// enduser.pseudo.id) are kept but rewritten by the id pattern.
var identityKeys = map[string]bool{
	"user.email": true, "user.account_uuid": true, "user.account_id": true,
	"organization.id": true, "user.name": true, "host.name": true,
	"github.copilot.user.login": true, "host.id": true,
}

// idKeys hold opaque ids of any shape; the whole value is replaced.
var idKeys = map[string]bool{
	"gen_ai.response.id": true, "request_id": true, "client_request_id": true,
	"github.copilot.service_request_id": true, "message.uuid": true,
}

// idPattern matches strings that look like opaque ids.
var idPattern = regexp.MustCompile(
	`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}` + // UUID
		`|\b(?:req|msg|toolu|user|chatcmpl|resp)_[0-9A-Za-z]{8,}` + // vendor ids
		`|\b[0-9a-f]{32,64}\b`) // long hex (hashes, pseudo ids)

// Sanitizer rewrites pdata in place. It is not safe for concurrent use.
type Sanitizer struct {
	ids map[string]string
}

// New returns a Sanitizer with an empty id map.
func New() *Sanitizer { return &Sanitizer{ids: map[string]string{}} }

// fake returns a stable replacement with the same shape as id.
func (s *Sanitizer) fake(id string) string {
	if f, ok := s.ids[id]; ok {
		return f
	}
	sum := sha256.Sum256([]byte("swarmwatch-fixture:" + id))
	h := hex.EncodeToString(sum[:])
	var f string
	switch {
	case len(id) == 36 && id[8] == '-':
		f = fmt.Sprintf("%s-%s-4%s-8%s-%s", h[0:8], h[8:12], h[13:16], h[17:20], h[20:32])
	case strings.Contains(id, "_"):
		i := strings.Index(id, "_")
		body := h
		for len(body) < len(id)-i-1 {
			body += h
		}
		f = id[:i+1] + "fx" + body[:len(id)-i-3]
	default:
		for len(h) < len(id) {
			h += h
		}
		f = h[:len(id)]
	}
	s.ids[id] = f
	return f
}

func (s *Sanitizer) str(v string) string {
	v = homePattern.ReplaceAllString(v, "~")
	return idPattern.ReplaceAllStringFunc(v, s.fake)
}

// errorEnvelope keeps the machine-readable fields of a JSON API error
// (e.g. {"type":"error","status":400,"error":{"type":…,"code":…}}) and
// drops human-readable messages. Non-JSON values are content.
func errorEnvelope(v string) string {
	var m map[string]any
	if json.Unmarshal([]byte(v), &m) != nil {
		return Redacted
	}
	keep := func(src map[string]any) map[string]any {
		out := map[string]any{}
		for _, k := range []string{"type", "status", "code"} {
			if x, ok := src[k]; ok {
				out[k] = x
			}
		}
		return out
	}
	out := keep(m)
	if inner, ok := m["error"].(map[string]any); ok {
		out["error"] = keep(inner)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// Attrs sanitises one attribute map in place.
func (s *Sanitizer) Attrs(m pcommon.Map) {
	m.RemoveIf(func(k string, _ pcommon.Value) bool { return identityKeys[k] })
	m.Range(func(k string, v pcommon.Value) bool {
		if errorKeys[k] && v.Type() == pcommon.ValueTypeStr {
			v.SetStr(errorEnvelope(v.Str()))
			return true
		}
		// Anything ingest would drop as content is redacted here too, so a
		// committed fixture never holds more than swarmwatch would store.
		if contentKeys[k] || redact.IsContentKey(k) {
			v.SetStr(Redacted)
			return true
		}
		if pathKeys[k] && v.Type() == pcommon.ValueTypeStr {
			v.SetStr("<PATH>")
			return true
		}
		if idKeys[k] && v.Type() == pcommon.ValueTypeStr {
			v.SetStr(s.fake(v.Str()))
			return true
		}
		s.value(v)
		return true
	})
}

func (s *Sanitizer) value(v pcommon.Value) {
	switch v.Type() {
	case pcommon.ValueTypeStr:
		v.SetStr(s.str(v.Str()))
	case pcommon.ValueTypeSlice:
		sl := v.Slice()
		for i := 0; i < sl.Len(); i++ {
			s.value(sl.At(i))
		}
	case pcommon.ValueTypeMap:
		s.Attrs(v.Map())
	}
}

// Traces sanitises traces in place.
func (s *Sanitizer) Traces(td ptrace.Traces) {
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		rs := rss.At(i)
		s.Attrs(rs.Resource().Attributes())
		sss := rs.ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			spans := sss.At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				sp := spans.At(k)
				sp.SetName(s.str(sp.Name()))
				if msg := sp.Status().Message(); msg != "" {
					sp.Status().SetMessage(s.str(msg))
				}
				s.Attrs(sp.Attributes())
				evs := sp.Events()
				for e := 0; e < evs.Len(); e++ {
					s.Attrs(evs.At(e).Attributes())
				}
				lks := sp.Links()
				for e := 0; e < lks.Len(); e++ {
					s.Attrs(lks.At(e).Attributes())
				}
			}
		}
	}
}

// Logs sanitises logs in place. Log bodies are treated as content unless they
// are a bare event name (Claude Code puts the event name in the body).
func (s *Sanitizer) Logs(ld plog.Logs) {
	rls := ld.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		rl := rls.At(i)
		s.Attrs(rl.Resource().Attributes())
		sls := rl.ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				lr := lrs.At(k)
				s.Attrs(lr.Attributes())
				if b := lr.Body(); b.Type() == pcommon.ValueTypeStr && strings.ContainsAny(b.Str(), " \n") {
					b.SetStr(Redacted)
				} else if b.Type() == pcommon.ValueTypeStr {
					b.SetStr(s.str(b.Str()))
				}
			}
		}
	}
}

// Metrics sanitises metric data point attributes in place.
func (s *Sanitizer) Metrics(md pmetric.Metrics) {
	rms := md.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		rm := rms.At(i)
		s.Attrs(rm.Resource().Attributes())
		sms := rm.ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				m := ms.At(k)
				switch m.Type() {
				case pmetric.MetricTypeSum:
					dps := m.Sum().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						s.Attrs(dps.At(d).Attributes())
					}
				case pmetric.MetricTypeGauge:
					dps := m.Gauge().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						s.Attrs(dps.At(d).Attributes())
					}
				case pmetric.MetricTypeHistogram:
					dps := m.Histogram().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						s.Attrs(dps.At(d).Attributes())
					}
				case pmetric.MetricTypeExponentialHistogram:
					dps := m.ExponentialHistogram().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						s.Attrs(dps.At(d).Attributes())
					}
				case pmetric.MetricTypeSummary:
					dps := m.Summary().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						s.Attrs(dps.At(d).Attributes())
					}
				}
			}
		}
	}
}

// Sink wraps another sink and sanitises everything before passing it on.
type Sink struct {
	S    *Sanitizer
	Next interface {
		ConsumeTraces(context.Context, ptrace.Traces) error
		ConsumeMetrics(context.Context, pmetric.Metrics) error
		ConsumeLogs(context.Context, plog.Logs) error
	}
}

// ConsumeTraces implements ingest.Sink.
func (k Sink) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	k.S.Traces(td)
	return k.Next.ConsumeTraces(ctx, td)
}

// ConsumeMetrics implements ingest.Sink.
func (k Sink) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	k.S.Metrics(md)
	return k.Next.ConsumeMetrics(ctx, md)
}

// ConsumeLogs implements ingest.Sink.
func (k Sink) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	k.S.Logs(ld)
	return k.Next.ConsumeLogs(ctx, ld)
}

// agyContentKeys are the fields of Antigravity CLI (agy) stream-json output
// that carry prompt, response, tool argument or tool result text, or a
// local path.
var agyContentKeys = map[string]bool{
	"text_delta": true, "response": true, "parameters": true, "output": true,
	"cwd": true, "error": true, "message": true, "structured_output": true,
}

// AgyStreamLine scrubs one line of agy's --output-format stream-json (or
// json) output: content fields become Redacted, other strings get the
// same id and home-directory rewriting as OTLP captures. Lines that are
// not JSON objects are dropped (nil).
func (s *Sanitizer) AgyStreamLine(line []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var v map[string]any
	if dec.Decode(&v) != nil {
		return nil
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(s.agyValue("", v)) != nil {
		return nil
	}
	return bytes.TrimRight(out.Bytes(), "\n")
}

func (s *Sanitizer) agyValue(key string, v any) any {
	if agyContentKeys[key] && v != nil {
		return Redacted
	}
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = s.agyValue(k, e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = s.agyValue(key, e)
		}
		return x
	case string:
		return s.str(x)
	}
	return v
}
