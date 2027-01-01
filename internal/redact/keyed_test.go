package redact_test

import (
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/redact"
)

// File and repo keys are always re-keyed with the install salt, even with
// KeepIdentity: a raw path sent by mistake never reaches the store.
func TestKeyedKeysAlwaysHashed(t *testing.T) {
	for _, keep := range []bool{false, true} {
		p := redact.Policy{Salt: "s", KeepIdentity: keep}
		a := map[string]string{"swarmwatch.file.key": "src/main.go", "swarmwatch.repo.key": "github.com/acme/app"}
		p.Attrs(a)
		if a["swarmwatch.file.key"] != p.Hash("src/main.go") || a["swarmwatch.repo.key"] != p.Hash("github.com/acme/app") {
			t.Errorf("keep=%v: %v", keep, a)
		}
	}
}
