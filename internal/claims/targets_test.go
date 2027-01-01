package claims_test

import (
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Claim targets are ids (proposal, run, turn, commit). A path, email or
// URL without spaces passed the old check and was stored in claims.targets
// and copied into alert summaries sent to ntfy/webhooks.
func TestClaimTargetsKeepOnlyIDs(t *testing.T) {
	b := model.Batch{Spans: []model.Span{{SpanID: "s1", AgentName: "coder", Runtime: "claude-code", End: time.Unix(10, 0),
		Attributes: map[string]string{claims.AttrClaimKind: claims.KindTestsPass,
			claims.AttrTargets: "/Users/alice/src/secret.go,alice@example.com,https://intra.example/x?q=1,51000000-0000-4000-8000-000000000001,abc123f"}}}}
	rs := claims.FromBatch(b)
	if len(rs) != 1 || len(rs[0].Claims) != 1 {
		t.Fatalf("%+v", rs)
	}
	got := strings.Join(rs[0].Claims[0].Targets, ",")
	if got != "51000000-0000-4000-8000-000000000001,abc123f" {
		t.Errorf("targets %q, want only the ids", got)
	}
}
