package ligus

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode"
)

// Ligus 2.1 values reach swarmwatch only as ids, enums, numbers and opaque
// keys (docs/spike/colony-contracts.md, "No content"). Every string the
// mapper copies from a 2.1 record goes through one of these: an enum is
// checked against the values Ligus defines (anything else becomes "other"
// or is dropped), and an identifier-shaped value is kept only when it looks
// like one.

// taskClasses are flow::task_class::CLASSES.
var taskClasses = set("triage", "review", "test", "docs", "refactor", "bugfix", "feature", "summarize", "ops", "question", "general")

// TaskClass maps a Ligus task class to the contract's class name: a known
// class as is, any other non-empty label to "other" (a label an agent typed
// may be text), empty to "".
func TaskClass(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch {
	case s == "":
		return ""
	case taskClasses[s]:
		return s
	}
	return "other"
}

// roles are flow::roles (the contract's swarmwatch.agent.role values).
var roles = set("proposer", "reviewer", "tool_runner", "stage", "conversation")

// arms are flow::arms plus the stop-upstream note experiment.
var (
	arms         = set("shadow", "routed", "direct")
	upstreamArms = set("note", "control")
)

// guard reason codes the guard view groups by: the sync verifier's
// QuarantineReason variants (sent as their Debug name, snake_cased here),
// the worker MCP role gate and the contract's examples.
var guardReasons = set("accepted", "unsigned", "unknown_device", "revoked_device", "bad_signature", "impersonation",
	"github_key_not_listed", "disputed_account_key", "role_floor", "not_in_roster", "join_approved", "policy", "cap",
	"name_collision", "egress_closed", "dearth_mode", "lockdown")

// oneOf returns s when it is in the allowed set, else other.
func oneOf(s string, allowed map[string]bool, other string) string {
	if allowed[s] {
		return s
	}
	return other
}

func set(vs ...string) map[string]bool {
	m := make(map[string]bool, len(vs))
	for _, v := range vs {
		m[v] = true
	}
	return m
}

// snake turns a camelCase or PascalCase enum name into snake_case
// (secretInDiff → secret_in_diff, BadSignature → bad_signature). Values
// already in snake_case pass through.
func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// GuardReason maps a guard decision's reason to a known short code, else
// "other": the field is a String on the Ligus side, so a free-text reason
// is possible and must not be exported.
func GuardReason(s string) string {
	return oneOf(snake(strings.TrimSpace(s)), guardReasons, "other")
}

var (
	uuidRE  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	slugRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	hexKeyR = regexp.MustCompile(`^[0-9a-f]{16,128}$`)
)

// IsUUID reports whether s is a UUID.
func IsUUID(s string) bool { return uuidRE.MatchString(s) }

// ident keeps an identifier-shaped value (a UUID, or a short slug such
// as an MCP server id, a runtime id or "relay") and replaces anything else
// (spaces, punctuation, long strings: likely text) with an opaque
// "x:<hash>" so rows still group without the value leaving Ligus.
//
// The hash is an HMAC under MapperConfig.HashKey (derived from the install
// salt) so a low-entropy value such as an email or hostname cannot be
// recovered by hashing candidates; with no key (tests, fixtures) it falls
// back to a plain hash.
func (m *Mapper) ident(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return ""
	case uuidRE.MatchString(s), slugRE.MatchString(s):
		return s
	}
	if len(m.cfg.HashKey) == 0 {
		return "x:" + hexHash("ligus|ident|"+s, 16)
	}
	h := hmac.New(sha256.New, m.cfg.HashKey)
	h.Write([]byte("ligus|ident|" + s))
	return "x:" + hex.EncodeToString(h.Sum(nil))[:16]
}

// scopeID is a coordinator lease's scope id. A workspace scope's id never
// reaches the store raw: newer exports carry Ligus's id_hash of it
// (scope_id_hash), pseudonymised exactly as ligus.workspace.id_hash so it
// joins with every fact's workspace; older exports carry the raw workspace
// id, which is hashed the same way first. Other scopes (a workflow run id)
// are checked like any id.
func (m *Mapper) scopeID(scope, hash, raw string) string {
	if hash = strings.TrimSpace(hash); hash != "" {
		return m.pid(hash)
	}
	raw = strings.TrimSpace(raw)
	if scope != "workspace" || raw == "" {
		return m.ident(raw)
	}
	if IsUUID(raw) {
		sum := sha256.Sum256([]byte(strings.ToLower(raw)))
		raw = hex.EncodeToString(sum[:8])
	}
	return m.pid(raw)
}

// literalSources are guard decision sources that name no one.
var literalSources = set("relay", "worker", "bearer")

// guardSource is a guard decision's source: Ligus's device hash, or a
// literal source, or an MCP server name for the MCP gate (kept like the
// tools.selected server); anything else (a phone's id, a caller) is an
// identity and is pseudonymised.
func (m *Mapper) guardSource(gate, hash, raw string) string {
	raw = strings.TrimSpace(raw)
	switch {
	case hash != "":
		return m.pid(hash)
	case raw == "":
		return ""
	case literalSources[raw]:
		return raw
	case gate == "mcp_tool":
		return m.ident(raw)
	}
	return m.pid(raw)
}

// cursorRE is a Ligus facts cursor (c1.<facts>.<signals>.<events>[.<n>])
// or unix milliseconds, the two forms `ligus facts export --since` takes.
var cursorRE = regexp.MustCompile(`^(c1(\.[0-9]{1,18}){3,4}|[0-9]{1,18})$`)

// ValidCursor reports whether s is a facts cursor the exporter may save and
// pass to the next export.
func ValidCursor(s string) bool { return cursorRE.MatchString(s) }

// opaqueKey keeps a Ligus flow key (lowercase hex HMAC) and drops anything
// else. swarmwatch re-keys file and repo keys with its install salt at
// ingest regardless (redact.keyedKeys).
func opaqueKey(s string) string {
	if hexKeyR.MatchString(s) {
		return s
	}
	return ""
}

// leaseScope maps lease::LeaseScope to the contract's scope.
func leaseScope(s string) string {
	switch s {
	case "workspace":
		return "workspace"
	case "workflowRun", "workflow_run":
		return "workflow_run"
	}
	return ""
}
