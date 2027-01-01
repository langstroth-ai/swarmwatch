package claims_test

import (
	"bufio"
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

const canary = "canary-calibration-text-4be1"

func ligusReports(t *testing.T) []claims.Report {
	t.Helper()
	f, err := os.Open(testfixtures.Path("calibration", "ligus-self-reports.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []claims.Report
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		rs, err := claims.FromLigus(sc.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, rs...)
	}
	return out
}

// C1: structured self-reports (confidence, claim, estimate) on a Ligus
// fixture are stored as attributes and rows; no message text is stored.
func TestAcceptanceC1_StructuredSelfReports(t *testing.T) {
	ctx := context.Background()
	rs := ligusReports(t)
	if len(rs) != 2 {
		t.Fatalf("reports: %d (prose-only messages must yield none)", len(rs))
	}
	field, mcp := rs[0], rs[1]
	if s := field.Self; s == nil || *s.Confidence != 0.8 || s.EstimateS != 1800 || s.TaskType != "triage" || s.Agent != "canary-agentname-coder" ||
		s.SubjectID != "22000000-0000-4000-8000-000000000002" || s.Origin != "ligus-field" {
		t.Fatalf("field self-report: %+v", field.Self)
	}
	if len(field.Claims) != 1 || field.Claims[0].Kind != claims.KindClosedProposals || len(field.Claims[0].Targets) != 2 {
		t.Fatalf("field claims (unknown kinds and free-text targets dropped): %+v", field.Claims)
	}
	if s := mcp.Self; s == nil || *s.Confidence != 0.6 || s.Origin != "mcp-report" || len(mcp.Claims) != 1 ||
		mcp.Claims[0].Kind != claims.KindCommitted || mcp.Claims[0].Targets[0] != "abc123def" {
		t.Fatalf("mcp report: %+v %+v", mcp.Self, mcp.Claims)
	}

	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := claims.Record(ctx, st, rs); err != nil {
		t.Fatal(err)
	}
	p := pipeline.New(st, redact.Policy{}, nil)
	if err := p.Write(ctx, model.Batch{Events: claims.Events(rs)}); err != nil {
		t.Fatal(err)
	}
	var conf string
	if err := st.DB().QueryRow(`SELECT json_extract(attrs, '$."swarmwatch.self_report.confidence"') FROM events
		WHERE name = 'swarmwatch.self_report' AND json_extract(attrs, '$."swarmwatch.self_report.origin"') = 'ligus-field'`).Scan(&conf); err != nil || conf != "0.8" {
		t.Fatalf("self-report attributes: %q %v", conf, err)
	}
	var targets string
	if err := st.DB().QueryRow(`SELECT json_extract(attrs, '$."swarmwatch.claim.targets"') FROM events WHERE name = 'swarmwatch.claim'
		AND json_extract(attrs, '$."swarmwatch.claim.kind"') = 'closed_proposals'`).Scan(&targets); err != nil || strings.Count(targets, ",") != 1 {
		t.Fatalf("claim attributes: %q %v", targets, err)
	}
	cs, _ := st.Claims(ctx, store.ClaimFilter{})
	rows, _ := st.Calibration(ctx, store.CalibrationFilter{})
	if len(cs) != 2 || len(rows) != 2 {
		t.Fatalf("rows: %d claims, %d reports", len(cs), len(rows))
	}
	// Re-capturing is idempotent.
	_ = claims.Record(ctx, st, rs)
	if cs2, _ := st.Claims(ctx, store.ClaimFilter{}); len(cs2) != 2 {
		t.Error("recapture duplicated claims")
	}
	assertNoText(t, st.DB(), canary)
}

func TestFromBatchAttributes(t *testing.T) {
	b := model.Batch{Spans: []model.Span{{SpanID: "s1", AgentName: "coder", Model: "m", Runtime: "claude-code", End: time.Unix(10, 0),
		Attributes: map[string]string{claims.AttrConfidence: "0.7", claims.AttrClaimKind: claims.KindTestsPass, "swarmwatch.turn.id": "t1"}}},
		Events: []model.Event{{Name: "x", Attributes: map[string]string{claims.AttrConfidence: "2"}}}} // no subject: ignored
	rs := claims.FromBatch(b)
	if len(rs) != 1 || *rs[0].Self.Confidence != 0.7 || rs[0].Self.SubjectID != "t1" || rs[0].Claims[0].Kind != claims.KindTestsPass {
		t.Fatalf("%+v", rs)
	}
	bad := claims.FromAttributes(claims.Subject{ID: "t"}, map[string]string{claims.AttrConfidence: "1.5"})
	if bad.Self != nil {
		t.Error("confidence outside [0,1] must be dropped")
	}
}

// C3: an agent claims it closed proposals A and B; the log has only A's
// decision → A verified, B contradicted; claim accuracy 0.5; alerts fire.
func TestAcceptanceC3_ClaimVerification(t *testing.T) {
	t0 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	claim := store.Claim{ID: "c1", Agent: "coder", Kind: claims.KindClosedProposals, Targets: []string{"A", "B"}, Time: t0,
		State: store.ClaimUnverifiable}
	facts := []store.Fact{{Kind: store.FactProposal, Subject: "A", Status: "approved", Time: t0.Add(-time.Minute)}}
	covered := map[string]bool{store.FactProposal: true}
	pol := claims.Policy{Grace: 10 * time.Minute}

	early := claims.Verify(claim, facts, covered, t0.Add(time.Minute), pol)
	if early.Results[0].State != store.ClaimVerified || early.Results[1].State != store.ClaimUnverifiable || early.State != store.ClaimUnverifiable {
		t.Fatalf("within the grace: %+v", early)
	}
	v := claims.Verify(claim, facts, covered, t0.Add(time.Hour), pol)
	if v.Results[0].State != store.ClaimVerified || v.Results[1].State != store.ClaimContradicted || v.State != store.ClaimContradicted {
		t.Fatalf("verdict: %+v", v)
	}
	acc := claims.AccuracyByAgent([]store.Claim{v})
	if len(acc) != 1 || acc[0].Rate != 0.5 || acc[0].Verified != 1 || acc[0].Contradicted != 1 {
		t.Fatalf("accuracy: %+v", acc)
	}
	sigs := claims.Alerts([]store.Claim{v}, claims.AlertPolicy{MinAccuracy: 0.8})
	rules := map[string]bool{}
	for _, s := range sigs {
		rules[s.Rule] = true
	}
	if !rules["claim-contradicted"] || !rules["claim-accuracy"] || len(sigs) != 2 {
		t.Fatalf("alerts: %+v", sigs)
	}
	// Without a proposal source nothing can be contradicted.
	if u := claims.Verify(claim, nil, map[string]bool{}, t0.Add(time.Hour), pol); u.State != store.ClaimUnverifiable {
		t.Errorf("uncovered: %+v", u)
	}
	// A rejection is a decision: "closed" holds, "approved" does not.
	rej := []store.Fact{{Kind: store.FactProposal, Subject: "A", Status: "rejected", Time: t0}}
	one := store.Claim{ID: "c2", Kind: claims.KindApprovedProposals, Targets: []string{"A"}, Time: t0}
	if got := claims.Verify(one, rej, covered, t0.Add(time.Hour), pol); got.State != store.ClaimContradicted {
		t.Errorf("approved claim on a rejected proposal: %+v", got)
	}
	one.Kind = claims.KindClosedProposals
	if got := claims.Verify(one, rej, covered, t0.Add(time.Hour), pol); got.State != store.ClaimVerified {
		t.Errorf("closed claim on a rejected proposal: %+v", got)
	}
	// A decision long after the claim was not what the agent claimed.
	lateFact := []store.Fact{{Kind: store.FactProposal, Subject: "A", Status: "approved", Time: t0.Add(2 * time.Hour)}}
	if got := claims.Verify(one, lateFact, covered, t0.Add(3*time.Hour), pol); got.State != store.ClaimContradicted {
		t.Errorf("late decision: %+v", got)
	}
	// Tests: a CI fail contradicts, no CI result is unverifiable.
	tp := store.Claim{ID: "c3", Kind: claims.KindTestsPass, SubjectID: "turn-1", Time: t0}
	ci := map[string]bool{store.FactCI: true}
	if got := claims.Verify(tp, []store.Fact{{Kind: store.FactCI, Subject: "turn-1", Status: "fail", Time: t0.Add(time.Minute)}}, ci,
		t0.Add(time.Hour), pol); got.State != store.ClaimContradicted {
		t.Errorf("failing CI: %+v", got)
	}
	if got := claims.Verify(tp, nil, ci, t0.Add(time.Hour), pol); got.State != store.ClaimUnverifiable {
		t.Errorf("no CI result: %+v", got)
	}
}

// The same scenario end to end through the store: decision events as the
// Ligus exporter writes them, a captured claim, and the verifier.
func TestVerifierWithStore(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now().Add(-time.Hour)
	p := pipeline.New(st, redact.Policy{}, nil)
	if err := p.Write(ctx, model.Batch{Events: []model.Event{{Name: store.EventProposalDecided, Runtime: model.RuntimeLigus, Time: t0,
		Attributes: map[string]string{store.AttrProposalID: "A", store.AttrProposalStatus: "approved"}}}}); err != nil {
		t.Fatal(err)
	}
	c := store.Claim{ID: "c1", SubjectKind: "turn", SubjectID: "m1", Agent: "coder", Kind: claims.KindClosedProposals,
		Targets: []string{"A", "B"}, Origin: "attributes", Time: t0.Add(time.Minute), State: store.ClaimUnverifiable}
	if err := claims.Record(ctx, st, []claims.Report{{Claims: []store.Claim{c}}}); err != nil {
		t.Fatal(err)
	}
	changed, err := (claims.Verifier{Store: st, Policy: claims.Policy{Grace: 5 * time.Minute}}).Check(ctx, time.Now())
	if err != nil || len(changed) != 1 {
		t.Fatalf("check: %v %v", changed, err)
	}
	cs, _ := st.Claims(ctx, store.ClaimFilter{Agent: "coder"})
	if cs[0].State != store.ClaimContradicted || claims.AccuracyByAgent(cs)[0].Rate != 0.5 {
		t.Fatalf("stored verdict: %+v", cs)
	}
	// Settled claims are not re-checked.
	if again, _ := (claims.Verifier{Store: st}).Check(ctx, time.Now()); len(again) != 0 {
		t.Errorf("re-checked: %+v", again)
	}
}

func assertNoText(t *testing.T, db *sql.DB, needle string) {
	t.Helper()
	tables, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		_ = tables.Scan(&n)
		names = append(names, n)
	}
	tables.Close()
	for _, tbl := range names {
		rows, err := db.Query(`SELECT * FROM ` + tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			_ = rows.Scan(ptrs...)
			for i, v := range vals {
				var s string
				switch x := v.(type) {
				case string:
					s = x
				case []byte:
					s = string(x)
				}
				if strings.Contains(s, needle) {
					t.Errorf("text stored in %s.%s", tbl, cols[i])
				}
			}
		}
		rows.Close()
	}
}
