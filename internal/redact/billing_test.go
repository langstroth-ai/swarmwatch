package redact

import (
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

const rawOrg = "3f6c1a2e-0b7d-4e59-9a41-7c2d5e8f9b10"

func claudeSpan(attrs map[string]string) model.Span {
	return model.Span{Runtime: model.RuntimeClaudeCode, Start: time.Unix(100, 0), Attributes: attrs}
}

func TestBillingHashStableWithinInstall(t *testing.T) {
	p := Policy{Salt: "install-a"}
	h1 := p.BillingHash("anthropic", "anthropic.organization_id", rawOrg)
	h2 := p.BillingHash("anthropic", "anthropic.organization_id", "  "+strings.ToUpper(rawOrg)+" ")
	if h1 != h2 {
		t.Fatalf("same raw id hashed differently: %s vs %s", h1, h2)
	}
	if len(h1) != 64 || strings.Contains(h1, rawOrg) {
		t.Fatalf("unexpected hash %q", h1)
	}
}

func TestBillingHashDiffersByKey(t *testing.T) {
	a := Policy{Salt: "install-a"}.BillingHash("anthropic", "anthropic.organization_id", rawOrg)
	b := Policy{Salt: "install-b"}.BillingHash("anthropic", "anthropic.organization_id", rawOrg)
	c := Policy{Salt: "install-a", BillingKey: []byte("tenant-key")}.BillingHash("anthropic", "anthropic.organization_id", rawOrg)
	if a == b || a == c || b == c {
		t.Fatalf("different keys must give unrelated hashes: %s %s %s", a, b, c)
	}
	// Domain separation: identity hash and other identifier types differ.
	p := Policy{Salt: "install-a"}
	if strings.Contains(p.Hash(rawOrg), a[:24]) {
		t.Fatal("billing hash must not equal the identity hash")
	}
	if p.BillingHash("openai", "openai.organization_id", rawOrg) == a {
		t.Fatal("provider/type must be part of the hashed input")
	}
}

func TestApplyReplacesOrgIDWithAccount(t *testing.T) {
	p := Policy{Salt: "install-a"}
	b := model.Batch{
		Spans: []model.Span{claudeSpan(map[string]string{
			"organization.id":        rawOrg,
			"user.account_id":        "acct-123",
			model.BillingAccountAttr: "ba_spoofed",
		})},
		Events: []model.Event{{Runtime: model.RuntimeClaudeCode, Time: time.Unix(200, 0), Attributes: map[string]string{"organization.id": rawOrg}}},
	}
	got := p.Apply(&b)
	if len(got) != 1 {
		t.Fatalf("sightings = %d, want 1 (deduped across records)", len(got))
	}
	s := got[0]
	want := BillingAccountID(p.BillingHash("anthropic", "anthropic.organization_id", rawOrg))
	if s.AccountID != want || s.Provider != "anthropic" || s.Identifier.KeyVersion != BillingKeyVersion {
		t.Fatalf("sighting = %+v, want account %s", s, want)
	}
	if !s.Time.Equal(time.Unix(200, 0)) {
		t.Errorf("sighting time = %v, want latest record time", s.Time)
	}
	a := b.Spans[0].Attributes
	if _, ok := a["organization.id"]; ok {
		t.Error("raw organization.id survived redaction")
	}
	if a[model.BillingAccountAttr] != want {
		t.Errorf("%s = %q, want %q (source value must not be trusted)", model.BillingAccountAttr, a[model.BillingAccountAttr], want)
	}
	if !strings.HasPrefix(a["user.account_id"], "h:") {
		t.Errorf("identity key should be hashed, got %q", a["user.account_id"])
	}
	if b.Events[0].Attributes[model.BillingAccountAttr] != want {
		t.Error("event not linked to billing account")
	}
}

func TestUnmappedBillingIdentifiersDropped(t *testing.T) {
	p := Policy{Salt: "install-a"}
	b := model.Batch{Spans: []model.Span{{
		Runtime: model.RuntimeCopilotCLI,
		Attributes: map[string]string{
			"organization.id":         rawOrg, // not mapped for Copilot
			"cloud.account.id":        "123456789012",
			"gen_ai.openai.org_id":    "org-abc",
			"azure.subscription_id":   "sub-1",
			model.BillingAccountAttr:  "ba_spoofed",
			"gen_ai.conversation.id":  "s1",
			"github.copilot.nano_aiu": "1",
		},
	}}}
	if got := p.Apply(&b); len(got) != 0 {
		t.Fatalf("sightings = %+v, want none", got)
	}
	a := b.Spans[0].Attributes
	for _, k := range []string{"organization.id", "cloud.account.id", "gen_ai.openai.org_id", "azure.subscription_id", model.BillingAccountAttr} {
		if _, ok := a[k]; ok {
			t.Errorf("%s should be dropped", k)
		}
	}
	if a["gen_ai.conversation.id"] != "s1" || a["github.copilot.nano_aiu"] != "1" {
		t.Errorf("unrelated attributes changed: %v", a)
	}
}

func TestCloudAccountMappedOnlyForCloudModelProvider(t *testing.T) {
	const acct = "111122223333"
	p := Policy{Salt: "install-a"}
	attrs := func(cloud, genai string) map[string]string {
		return map[string]string{"cloud.provider": cloud, "cloud.account.id": acct, "gen_ai.provider.name": genai}
	}
	cases := []struct {
		name, cloud, genai, provider, typ string
	}{
		{"bedrock", "aws", "aws.bedrock", "aws-bedrock", "aws.account_id"},
		{"vertex", "gcp", "gcp.vertex_ai", "google", "google.project_id"},
		{"azure openai", "azure", "azure.ai.openai", "azure-openai", "azure.subscription_id"},
		{"anthropic on ec2", "aws", "anthropic", "", ""},
		{"no genai", "aws", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := model.Batch{Spans: []model.Span{{Runtime: "triage-agent", Attributes: attrs(tc.cloud, tc.genai)}}}
			got := p.Apply(&b)
			a := b.Spans[0].Attributes
			if _, ok := a["cloud.account.id"]; ok {
				t.Fatal("raw cloud.account.id survived")
			}
			if tc.provider == "" {
				if len(got) != 0 || a[model.BillingAccountAttr] != "" {
					t.Fatalf("host cloud account must be dropped, not billed: %+v %v", got, a)
				}
				return
			}
			if len(got) != 1 || got[0].Provider != tc.provider || got[0].Identifier.Type != tc.typ {
				t.Fatalf("sightings = %+v", got)
			}
			if want := BillingAccountID(p.BillingHash(tc.provider, tc.typ, acct)); a[model.BillingAccountAttr] != want {
				t.Errorf("account attr = %q, want %q", a[model.BillingAccountAttr], want)
			}
		})
	}
}
