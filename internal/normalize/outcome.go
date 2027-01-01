package normalize

import (
	"encoding/json"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Outcome and error normalisation shared by the runtime mappers
// (DESIGN.md §5.3). Mappers set model.Span.Outcome / model.Event.Outcome
// and the OTel error.type attribute (model.ErrorTypeAttr); free-text error
// messages are left for redaction to drop.

// refusalReasons are finish/stop reasons that mean the model declined.
var refusalReasons = map[string]bool{"refusal": true, "content_filter": true}

// finishReasons returns the finish reasons in a, from the GenAI array
// attribute (flattened to JSON) or a plain stop_reason string.
func finishReasons(a attrs, keys ...string) []string {
	var out []string
	for _, k := range keys {
		v := a[k]
		if v == "" {
			continue
		}
		var arr []string
		if strings.HasPrefix(v, "[") && json.Unmarshal([]byte(v), &arr) == nil {
			out = append(out, arr...)
		} else {
			out = append(out, v)
		}
	}
	return out
}

func refused(reasons []string) bool {
	for _, r := range reasons {
		if refusalReasons[strings.ToLower(r)] {
			return true
		}
	}
	return false
}

// isFalse reports whether a boolean-ish attribute is explicitly false.
func isFalse(v string) bool { return strings.EqualFold(v, "false") || v == "0" }

// setErrorType sets error.type from the first non-empty candidate unless
// the source already set it.
func setErrorType(a attrs, candidates ...string) {
	if a[model.ErrorTypeAttr] != "" {
		return
	}
	for _, c := range candidates {
		if c = strings.TrimSpace(c); c != "" && c != "undefined" {
			a[model.ErrorTypeAttr] = c
			return
		}
	}
}

// apiErrorCode extracts the machine-readable code from a JSON API error
// envelope such as {"type":"error","status":400,"error":{"type":
// "invalid_request_error","code":"model_not_found"}}. It returns "" for
// anything else; the message text itself is never used.
func apiErrorCode(v string) string {
	var env struct {
		Code  string `json:"code"`
		Type  string `json:"type"`
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if !strings.HasPrefix(strings.TrimSpace(v), "{") || json.Unmarshal([]byte(v), &env) != nil {
		return ""
	}
	for _, c := range []string{env.Error.Code, env.Error.Type, env.Code} {
		if c != "" {
			return c
		}
	}
	if env.Type != "error" {
		return env.Type
	}
	return ""
}

// genaiOutcome classifies a GenAI-convention span or event: a refusal
// finish reason is refused, an error.type is an error, else unknown (the
// run-graph assembler decides success at turn level).
func genaiOutcome(a attrs) model.Outcome {
	switch {
	case refused(finishReasons(a, "gen_ai.response.finish_reasons")):
		return model.OutcomeRefused
	case a[model.ErrorTypeAttr] != "":
		return model.OutcomeError
	}
	return model.OutcomeUnknown
}
