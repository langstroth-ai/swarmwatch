package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Billing-account identifiers (docs/adr/0005-billing-accounts.md).
//
// Provider org/account ids are useful for cost attribution but must never
// be stored or shown raw. Redaction replaces each known identifier with a
// keyed hash (HMAC-SHA256 under a per-install or per-tenant key), sets
// model.BillingAccountAttr to the derived account id, and reports a
// sighting so the store can record the account. Identifier-looking keys
// that are not mapped for the record's runtime are dropped.

// BillingKeyVersion is the version of the key derivation below. Rotation
// bumps it; old hashes stay valid under their recorded version.
const BillingKeyVersion = 1

// billingKeyLabel separates billing hashes from identity hashes made with
// the same install salt.
const billingKeyLabel = "swarmwatch/billing-account/v1"

type billingIdent struct {
	provider string
	typ      string
}

// billingIDKeys maps runtime -> attribute key -> the identifier it carries.
// Only identifiers observed in real telemetry (docs/spike/
// telemetry-inventory.md) are listed. Copilot CLI (1.0.106, 1.0.111) and
// Codex CLI (0.145.0) emit no org, project or account id: Copilot's seat
// and Codex's ChatGPT plan are declared in config instead (ADR 0005); the
// OpenAI org/project ids of API-key use will be mapped when a capture shows
// them. Cloud accounts of cloud model services are mapped for any runtime
// by cloudAccountIdent.
var billingIDKeys = map[string]map[string]billingIdent{
	model.RuntimeClaudeCode: {
		"organization.id": {provider: "anthropic", typ: "anthropic.organization_id"},
	},
}

// cloudAccountIdents maps a semconv cloud.provider to the billing
// identifier its cloud.account.id stands for, when the record's GenAI
// provider (gen_ai.provider.name, or the pre-1.37 gen_ai.system) is that
// cloud's model service: the account then pays for the model calls. A
// cloud.account.id next to any other model provider (e.g. an agent on EC2
// calling the Anthropic API) is the host's account, not the model's, and is
// dropped like every other unmapped identifier.
var cloudAccountIdents = map[string]struct {
	genai map[string]bool
	id    billingIdent
}{
	"aws": {genai: map[string]bool{"aws.bedrock": true},
		id: billingIdent{provider: "aws-bedrock", typ: "aws.account_id"}},
	"gcp": {genai: map[string]bool{"gcp.vertex_ai": true, "gcp.gemini": true, "gcp.gen_ai": true, "vertex_ai": true},
		id: billingIdent{provider: "google", typ: "google.project_id"}},
	"azure": {genai: map[string]bool{"azure.ai.openai": true, "azure.ai.inference": true, "az.ai.openai": true, "az.ai.inference": true},
		id: billingIdent{provider: "azure-openai", typ: "azure.subscription_id"}},
}

// cloudAccountIdent returns the billing identifier of a's cloud.account.id,
// if a's model provider is the cloud's own model service.
func cloudAccountIdent(a map[string]string) (billingIdent, bool) {
	c, ok := cloudAccountIdents[a["cloud.provider"]]
	if !ok {
		return billingIdent{}, false
	}
	if c.genai[a["gen_ai.provider.name"]] || c.genai[a["gen_ai.system"]] {
		return c.id, true
	}
	return billingIdent{}, false
}

// billingLikeSuffixes match attribute keys that look like a provider org,
// project, tenant or account id. Unmapped ones are dropped: an unknown
// identifier defaults to gone, not stored raw.
var billingLikeSuffixes = []string{
	"organization.id", "organization_id", "org.id", "org_id",
	"enterprise.id", "enterprise_id", "project.id", "project_id",
	"subscription.id", "subscription_id", "tenant.id", "tenant_id",
	"account.id", "account_id", "billing_account", "billing.account",
}

func looksLikeBillingID(k string) bool {
	k = strings.ToLower(k)
	for _, s := range billingLikeSuffixes {
		if k == s || strings.HasSuffix(k, "."+s) || strings.HasSuffix(k, "_"+s) {
			return true
		}
	}
	return false
}

// billingKey returns the HMAC key for billing identifiers: BillingKey if
// set, else derived from Salt so a single-user install has one secret to
// back up.
func (p Policy) billingKey() []byte {
	if len(p.BillingKey) > 0 {
		return p.BillingKey
	}
	m := hmac.New(sha256.New, []byte(p.Salt))
	m.Write([]byte(billingKeyLabel))
	return m.Sum(nil)
}

// BillingHash returns the full keyed hash (hex) of a raw provider
// identifier of the given provider and type.
func (p Policy) BillingHash(provider, typ, raw string) string {
	m := hmac.New(sha256.New, p.billingKey())
	m.Write([]byte(provider))
	m.Write([]byte{0})
	m.Write([]byte(typ))
	m.Write([]byte{0})
	m.Write([]byte(strings.ToLower(strings.TrimSpace(raw))))
	return hex.EncodeToString(m.Sum(nil))
}

// BillingAccountID is the account id derived from an identifier hash: a
// short prefix, safe to show in views and attributes.
func BillingAccountID(hash string) string {
	if len(hash) > 16 {
		hash = hash[:16]
	}
	return "ba_" + hash
}

// billingAttrs handles billing identifiers in a. It runs after content,
// path and identity handling, and must not range over a while adding keys.
func (p Policy) billingAttrs(runtime string, a map[string]string, see func(model.BillingSighting)) {
	// A source may not assert an account id itself.
	delete(a, model.BillingAccountAttr)
	var accountID string
	for k, v := range a {
		if identityKeys[k] { // handled by the identity policy
			continue
		}
		id, ok := billingIDKeys[runtime][k]
		if !ok && k == "cloud.account.id" {
			id, ok = cloudAccountIdent(a)
		}
		if ok {
			delete(a, k)
			if strings.TrimSpace(v) == "" {
				continue
			}
			h := p.BillingHash(id.provider, id.typ, v)
			if accountID == "" {
				accountID = BillingAccountID(h)
			}
			if see != nil {
				see(model.BillingSighting{
					AccountID:  BillingAccountID(h),
					Provider:   id.provider,
					Identifier: model.BillingIdentifier{Type: id.typ, Hash: h, KeyVersion: BillingKeyVersion},
				})
			}
			continue
		}
		if looksLikeBillingID(k) {
			delete(a, k)
		}
	}
	if accountID != "" {
		a[model.BillingAccountAttr] = accountID
	}
}
