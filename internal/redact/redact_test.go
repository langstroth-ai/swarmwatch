package redact

import (
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

func TestIdentityKeysHashed(t *testing.T) {
	p := Policy{Salt: "install-a"}
	raw := map[string]string{
		"user.email":        "someone@example.com",
		"user.id":           "d9e4d38c670bacfbbcd619aa3660cad557e1a56bb1260f556aa48a758211208d",
		"enduser.pseudo.id": "a840365132496cf22fd78d268acd147f",
		"user.account_uuid": "11111111-2222-4333-8444-555555555555",
		"host.id":           "0F1E2D3C-4B5A-6978-8796-A5B4C3D2E1F0", // an SDK host detector's hardware id
	}
	for _, rt := range []string{model.RuntimeClaudeCode, model.RuntimeCopilotCLI, ""} {
		a := map[string]string{}
		for k, v := range raw {
			a[k] = v
		}
		b := model.Batch{Spans: []model.Span{{Runtime: rt, Attributes: a}}}
		p.Apply(&b)
		for k, v := range raw {
			got := b.Spans[0].Attributes[k]
			if !strings.HasPrefix(got, "h:") || strings.Contains(got, v) {
				t.Errorf("runtime %q: %s = %q, want salted hash", rt, k, got)
			}
			if got != p.Hash(v) {
				t.Errorf("runtime %q: %s hash not stable", rt, k)
			}
		}
	}
	if !IsIdentityKey("user.id") || !IsIdentityKey("enduser.pseudo.id") || !IsIdentityKey("host.id") || IsIdentityKey("session.id") ||
		IsIdentityKey("host.name") || IsIdentityKey("swarmwatch.host.name") {
		t.Error("IsIdentityKey mismatch")
	}
}

func TestKeepIdentity(t *testing.T) {
	a := map[string]string{"user.id": "abc", "prompt": "secret"}
	Policy{KeepIdentity: true}.Attrs(a)
	if a["user.id"] != "abc" {
		t.Errorf("KeepIdentity hashed user.id: %q", a["user.id"])
	}
	if _, ok := a["prompt"]; ok {
		t.Error("content must be dropped even with KeepIdentity")
	}
}
