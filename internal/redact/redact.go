// Package redact enforces the content and identity policy (DESIGN.md §11)
// on normalised records before anything reaches the store. It is not
// optional: the pipeline always runs it.
//
// Defaults:
//   - content attributes (prompts, responses, messages, tool I/O) are dropped
//     even if a source sends them;
//   - identity attributes (emails, account ids) are hashed with a tenant salt;
//   - provider billing identifiers (org/account ids) are replaced by a keyed
//     hash and a billing account id; unknown ones are dropped (billing.go);
//   - file paths and repository names are dropped;
//   - everything else must be on the allowlist (allowlist.go) with a value
//     of the expected shape, or it is dropped: an attribute the store has
//     no use for is never kept, whatever its key.
package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Policy configures redaction. The zero value is the safe default.
type Policy struct {
	// Salt keys the identity hash. Use a per-install random value so hashes
	// can't be reversed with a dictionary of known emails.
	Salt string
	// KeepIdentity keeps identity attributes in clear text.
	KeepIdentity bool
	// BillingKey keys billing-identifier hashes (ADR 0005). Empty derives
	// it from Salt. Multi-tenant deployments set one per tenant.
	BillingKey []byte
	// KeepLabels are extra metric label names to keep (on scraped and
	// OTLP points), with the same value shape rules: the labels the
	// operator's power metrics and alert rules match on, and
	// -keep-metric-labels.
	KeepLabels map[string]bool
}

// contentKeys are always dropped (content capture is a later, opt-in
// feature with its own table and TTL).
var contentKeys = map[string]bool{
	"prompt": true, "prompt_text": true, "user_prompt": true, "response": true,
	"gen_ai.input.messages": true, "gen_ai.output.messages": true,
	"gen_ai.system_instructions": true, "gen_ai.prompt": true, "gen_ai.completion": true,
	"gen_ai.tool.call.arguments": true, "gen_ai.tool.call.result": true,
	"tool_input": true, "tool_output": true, "tool.output": true, "tool_parameters": true,
	"error.message": true, "body": true,
	"error":         true, // free-text API error (Claude Code api_error, Gemini api_error)
	"arguments":     true, // Codex tool_result tool input
	"output":        true, // Codex tool_result tool output
	"function_args": true, // Gemini tool_call tool input
	"response_text": true, // Gemini api_response body (when logging is on)
	"request_text":  true, // Gemini api_request body (when logging is on)
	// Generic GenAI instrumentations and semconv free text.
	"llm.prompts": true, "input.value": true, "output.value": true,
	"traceloop.entity.input": true, "traceloop.entity.output": true,
	"gen_ai.tool.description": true, "gen_ai.tool.definitions": true,
	"gen_ai.agent.description": true,
	"exception.message":        true, "exception.stacktrace": true,
	"db.statement": true, "db.query.text": true, "url.full": true, "url.query": true,
	"process.command_args": true, "process.command": true, "process.owner": true,
}

// contentPrefixes drop indexed message attributes (OpenLLMetry
// gen_ai.prompt.N.content, OpenInference llm.input_messages.N...).
var contentPrefixes = []string{
	"gen_ai.prompt.", "gen_ai.completion.", "llm.input_messages.", "llm.output_messages.",
	"llm.prompts.", "llm.tools.", "traceloop.entity.",
}

// MaxValueLen bounds any attribute value that survives the key lists.
// Identifiers, enums, names and counters are far shorter; a longer value is
// free text (a prompt under a key no list names, a stack trace) or an
// amplification attempt, and is dropped.
const MaxValueLen = 512

// contentLeaves are last key segments that name free text whatever the
// namespace (vendor.user.message.content, x.request.prompt): a runtime that
// adds a content attribute under a new key is caught before a mapper
// learns about it.
var contentLeaves = map[string]bool{
	"content": true, "text": true, "prompt": true, "message": true, "body": true, "query": true,
	"arguments": true, "args": true, "input": true, "output": true, "completion": true,
	"response": true, "stacktrace": true, "statement": true, "messages": true,
}

// credentialLeaves are last key segments (lower case, '-' read as '_')
// that name a credential whatever the namespace: an HTTP header captured
// as an attribute (http.request.header.authorization), a vendor's api_key.
var credentialLeaves = map[string]bool{
	"authorization": true, "proxy_authorization": true, "cookie": true, "set_cookie": true,
	"password": true, "passwd": true, "secret": true, "client_secret": true,
	"token": true, "access_token": true, "refresh_token": true, "id_token": true, "session_token": true,
	"api_key": true, "apikey": true, "x_api_key": true, "private_key": true,
	"credential": true, "credentials": true, "bearer": true,
}

// secretValue matches values shaped like credentials, under any key:
// provider API keys, GitHub/GitLab/Slack/AWS/Google tokens, bearer and
// basic auth headers, JWTs and URLs with userinfo.
var secretValue = regexp.MustCompile(`(?i)` +
	`\bsk-[a-z0-9_-]{16,}|\bsk_(live|test)_[a-z0-9]{16,}|` +
	`\b(ghp|gho|ghu|ghs|ghr)_[a-z0-9]{20,}|\bgithub_pat_[a-z0-9_]{20,}|\bglpat-[a-z0-9_-]{16,}|` +
	`\bxox[abposr]-[a-z0-9-]{10,}|\b(akia|asia)[0-9a-z]{16}\b|\baiza[0-9a-z_-]{30,}|` +
	`\b(bearer|basic)\s+[a-z0-9._~+/=-]{8,}|` +
	`\beyj[a-z0-9_-]{8,}\.eyj[a-z0-9_-]{4,}\.|` +
	`[a-z][a-z0-9+.-]*://[^/\s:@]*:[^/\s@]+@`)

// normKey lower-cases k and reads '-' as '_' so key-list checks cannot be
// bypassed by case (Prompt, GEN_AI.INPUT.MESSAGES) or header spelling.
func normKey(k string) string { return strings.ReplaceAll(strings.ToLower(k), "-", "_") }

func leaf(k string) string {
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		return k[i+1:]
	}
	return k
}

func isCredentialKey(k string) bool { return credentialLeaves[leaf(normKey(k))] }

// nestedLeaks reports whether v is a JSON object or array (normalize
// flattens nested OTLP maps and slices to JSON) that carries a content or
// credential key at any depth.
func nestedLeaks(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" || (t[0] != '{' && t[0] != '[') {
		return false
	}
	var x any
	if json.Unmarshal([]byte(t), &x) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(x any) bool {
		switch n := x.(type) {
		case map[string]any:
			for k, c := range n {
				if isContentKey(k) || isCredentialKey(k) || walk(c) {
					return true
				}
			}
		case []any:
			for _, c := range n {
				if walk(c) {
					return true
				}
			}
		}
		return false
	}
	return walk(x)
}

func isContentKey(k string) bool {
	k = normKey(k)
	if contentKeys[k] {
		return true
	}
	if contentLeaves[leaf(k)] {
		return true
	}
	for _, p := range contentPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// identityKeys are hashed (or kept, with KeepIdentity). Pseudonymous ids
// are hashed too (maintainer decision): Claude Code's user.id is a stable
// per-user hash and Copilot's enduser.pseudo.id a stable per-user pseudo
// id, so either would correlate one person across installs if kept.
var identityKeys = map[string]bool{
	"user.email": true, "user.account_uuid": true, "user.account_id": true,
	"user.name": true, "enduser.id": true, "github.copilot.user.login": true,
	"user.id":           true, // Claude Code (64-hex per-user id)
	"enduser.pseudo.id": true, // Copilot CLI
	// OpenTelemetry host.id: SDK host detectors fill it with the machine's
	// hardware or OS install id (macOS IOPlatformUUID, /etc/machine-id),
	// which identifies the computer. Hashing keeps it joinable as a
	// liveness key; the shown host name comes from host.name.
	"host.id": true,
}

// identityLeaves are last key segments (lower case, '-' read as '_') that
// name a person whatever the namespace (litellm end_user, vendor.user.email).
var identityLeaves = map[string]bool{
	"email": true, "user_email": true, "user": true, "end_user": true, "enduser": true,
	"login": true, "username": true, "user_name": true,
}

// emailValue matches a value that is an email address.
var emailValue = regexp.MustCompile(`(?i)^\s*[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,}\s*$`)

// identityKey reports whether k names a person or machine identity: one of
// identityKeys, or a key whose last segment is an identity leaf.
func identityKey(k string) bool {
	if identityKeys[strings.ToLower(k)] {
		return true
	}
	l := leaf(normKey(k))
	return identityLeaves[l] || strings.HasSuffix(l, "_email")
}

// IsIdentityKey reports whether k is an identity attribute (hashed by
// default).
func IsIdentityKey(k string) bool { return identityKey(k) }

// hashed matches a value Hash produced.
var hashed = regexp.MustCompile(`^h:[0-9a-f]{24}$`)

// pathKeys hold file paths or repo names and are dropped.
var pathKeys = map[string]bool{
	"file_path": true, "file.path": true, "code.filepath": true, "repository": true,
	"vcs.repository.url.full": true, "process.command_line": true, "process.executable.path": true,
	"cwd": true, "code.file.path": true, "workspace.host_paths": true, "process.working_directory": true,
}

// keyedKeys are opaque workspace keys (docs/spike/colony-contracts.md): a
// file or repo key a source derived from a path. They are always re-keyed
// with the install salt, so even a source that sends a raw path by mistake
// never gets it into the store, and keys stay joinable within an install.
var keyedKeys = map[string]bool{
	"swarmwatch.file.key": true, "swarmwatch.repo.key": true,
}

// IsContentKey reports whether k is a content attribute.
func IsContentKey(k string) bool { return isContentKey(k) }

// Hash returns the salted identity hash used for v.
func (p Policy) Hash(v string) string {
	m := hmac.New(sha256.New, []byte(p.Salt))
	m.Write([]byte(strings.ToLower(strings.TrimSpace(v))))
	return "h:" + hex.EncodeToString(m.Sum(nil))[:24]
}

// Attrs applies the policy to an attribute map in place. With no runtime
// known, every billing-identifier-like key is dropped.
func (p Policy) Attrs(a map[string]string) { p.attrs("", a, nil, false) }

// dropContent deletes content, credential, path and secret-shaped entries.
func dropContent(a map[string]string) {
	for k, v := range a {
		if isContentKey(k) || isCredentialKey(k) || pathKeys[strings.ToLower(k)] || len(v) > MaxValueLen ||
			secretValue.MatchString(v) || nestedLeaks(v) {
			delete(a, k)
		}
	}
}

// identity hashes identity attributes, keyed workspace keys and
// email-shaped values under any key. A value that is already a hash
// (existing rows) is left alone so it still joins.
func (p Policy) identity(a map[string]string) {
	for k, v := range a {
		if hashed.MatchString(v) {
			continue
		}
		switch lk := strings.ToLower(k); {
		case keyedKeys[lk]:
			a[k] = p.Hash(v)
		case identityKey(k) && !p.KeepIdentity:
			a[k] = p.Hash(v)
		case emailValue.MatchString(v) && (!p.KeepIdentity || !identityKey(k)):
			a[k] = p.Hash(v)
		}
	}
}

// keptWhole reports keys kept whatever the allowlist says: hashed identity
// values, re-keyed workspace keys, and the derived billing account id.
func (p Policy) keptWhole(a map[string]string, labels bool) func(string) bool {
	return func(k string) bool {
		v := a[k]
		switch {
		case labels && p.KeepLabels[k]:
			return tokenShaped(v, maxTok, maxSpaces)
		case k == model.BillingAccountAttr:
			return billingAccountShaped(v)
		case keyedKeys[strings.ToLower(k)]:
			return hashed.MatchString(v)
		case identityKeys[strings.ToLower(k)]:
			return hashed.MatchString(v) || (p.KeepIdentity && tokenShaped(v, maxTok, maxSpaces))
		}
		return false
	}
}

func billingAccountShaped(v string) bool {
	if !strings.HasPrefix(v, "ba_") || len(v) != 19 {
		return false
	}
	_, err := hex.DecodeString(v[3:])
	return err == nil
}

// attrs applies the policy to a. labels selects the metric-label
// allowlist; scraped marks Prometheus labels from a configured scrape
// target (see scrapedLabels).
func (p Policy) attrs(runtime string, a map[string]string, see func(model.BillingSighting), labels bool) {
	dropContent(a)
	p.identity(a)
	p.billingAttrs(runtime, a, see)
	keepAllowed(a, labels, p.keptWhole(a, labels))
}

// scrapedLabels applies the policy to the labels of a point scraped from a
// configured Prometheus target. Only labels on scrapeLabelAllow (or named
// in KeepLabels) are kept, with a short single-line value; identities
// (LiteLLM end_user, user, team_alias, api_key_alias) are hashed.
func (p Policy) scrapedLabels(a map[string]string) {
	dropContent(a)
	for k, v := range a {
		if scrapeIdentityLabels[strings.ToLower(k)] && !hashed.MatchString(v) && !p.KeepIdentity {
			a[k] = p.Hash(v)
		}
	}
	p.identity(a)
	for k, v := range a {
		keep := scrapeLabelAllow[k] || p.KeepLabels[k] || (scrapeIdentityLabels[strings.ToLower(k)] && hashed.MatchString(v))
		if !keep || !promLabelName(k) || !tokenShaped(v, maxTok, maxSpaces) {
			delete(a, k)
		}
	}
}

// scrapeLabelAllow are the exporter labels kept on scraped points:
// inference servers (vLLM, llama.cpp, Ollama), LiteLLM-style gateways and
// GPU and power exporters. Others (an operator's own) are kept when
// a power metric or alert rule names them, or with -keep-metric-labels.
var scrapeLabelAllow = map[string]bool{
	"endpoint": true, "model": true, "model_name": true, "engine": true, "finished_reason": true,
	"quantile": true, "slot": true, "instance": true, "job": true, "host": true, "hostname": true, "Hostname": true,
	"gpu": true, "GPU_I_ID": true, "UUID": true, "uuid": true, "device": true, "modelName": true, "minor_number": true,
	"sensor": true, "zone": true, "domain": true, "package": true, "cpu": true, "socket": true, "node": true,
	"type": true, "status": true, "code": true, "method": true, "outcome": true, "provider": true, "plan": true,
	"model_group": true, "requested_model": true, "api_provider": true, "litellm_model_name": true,
	"exception_status": true, "exception_class": true, "token_type": true,
}

// scrapeIdentityLabels are gateway labels that name a person, team or key
// owner (LiteLLM's Prometheus metrics). They are kept only hashed.
var scrapeIdentityLabels = map[string]bool{
	"end_user": true, "user": true, "user_email": true, "team_alias": true, "team": true,
	"api_key_alias": true, "hashed_api_key": true, "user_id": true, "team_id": true, "key_alias": true,
}

func promLabelName(k string) bool {
	if k == "" || len(k) > 64 {
		return false
	}
	for i, c := range k {
		switch {
		case c == '_', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// Redacted replaces a record field (span or event name, model, agent or
// tool name, ids) that is free text or secret shaped.
const Redacted = "[redacted]"

// MaxFieldLen bounds a source-provided record field (span or event name,
// model, agent or tool name, ids).
const MaxFieldLen = 128

// Field bounds a source-provided record field: a value that is not a short
// single-line name (longer than MaxFieldLen, a control character, more than
// a few spaces) is free text and is replaced whole; credential-shaped
// substrings (API keys, bearer tokens, URL userinfo) are masked.
func Field(v string) string {
	if !tokenShaped(v, MaxFieldLen, maxSpaces) {
		return Redacted
	}
	if secretValue.MatchString(v) {
		return secretValue.ReplaceAllString(v, Redacted)
	}
	return v
}

// Batch applies the policy to every record in b, in place.
func (p Policy) Batch(b *model.Batch) { p.Apply(b) }

// Apply applies the policy to every record in b, in place, and returns one
// sighting per distinct billing identifier seen (latest record time wins).
// Sightings carry only hashes, never the raw identifier.
func (p Policy) Apply(b *model.Batch) []model.BillingSighting {
	var out []model.BillingSighting
	idx := map[string]int{}
	see := func(t time.Time) func(model.BillingSighting) {
		return func(s model.BillingSighting) {
			s.Time = t
			if i, ok := idx[s.Identifier.Hash]; ok {
				if t.After(out[i].Time) {
					out[i].Time = t
				}
				return
			}
			idx[s.Identifier.Hash] = len(out)
			out = append(out, s)
		}
	}
	for i := range b.Spans {
		sp := &b.Spans[i]
		p.attrs(sp.Runtime, sp.Attributes, see(sp.Start), false)
		for _, f := range []*string{&sp.Name, &sp.SessionID, &sp.AgentID, &sp.ParentAgent, &sp.AgentName, &sp.Model, &sp.ToolName} {
			*f = Field(*f)
		}
	}
	for i := range b.Events {
		ev := &b.Events[i]
		p.attrs(ev.Runtime, ev.Attributes, see(ev.Time), false)
		for _, f := range []*string{&ev.Name, &ev.SessionID, &ev.AgentID, &ev.ParentAgent, &ev.Model} {
			*f = Field(*f)
		}
	}
	for i := range b.Metrics {
		m := &b.Metrics[i]
		if m.Scraped {
			p.scrapedLabels(m.Labels)
		} else {
			p.attrs(m.Runtime, m.Labels, see(m.Time), true)
		}
		m.Name = Field(m.Name)
	}
	return out
}
