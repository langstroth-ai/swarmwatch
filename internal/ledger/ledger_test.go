package ledger_test

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

type env struct {
	st   *sqlite.Store
	w    *ledger.Writer
	p    *pipeline.Pipeline
	pol  redact.Policy
	decl []ledger.Declared
}

func newEnv(t *testing.T, cfgJSON string) *env {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var cfg *cost.Config
	if cfgJSON != "" {
		if cfg, err = cost.ParseConfig([]byte(cfgJSON)); err != nil {
			t.Fatal(err)
		}
	}
	pol := redact.Policy{Salt: "test"}
	decl, err := ledger.DeclareAccounts(cfg, pol)
	if err != nil {
		t.Fatal(err)
	}
	w, err := ledger.New(st, nil, cfg, decl, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.SyncConfig(ctx, st, cfg, decl, time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	return &env{st: st, w: w, p: pipeline.New(ledger.Hook(st, w), pol, nil), pol: pol, decl: decl}
}

// testOrgID stands in for Claude Code's organization.id, which the
// sanitised fixtures don't carry; it is stamped on every record the way
// Claude Code does, and must never reach the store raw.
const testOrgID = "org-raw-0000-test-identifier"

func (e *env) replay(t *testing.T, fixture string) {
	t.Helper()
	ctx := context.Background()
	if err := ingest.ReplayFile(ctx, testfixtures.OTLP(fixture), e.p); err != nil {
		t.Fatal(err)
	}
	if err := e.w.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

// replayWithOrg loads a Claude Code fixture, stamps organization.id on
// every span and event, and writes it through the pipeline.
func (e *env) replayWithOrg(t *testing.T, fixture string) {
	t.Helper()
	ctx := context.Background()
	b := testfixtures.Load(t, fixture)
	for i := range b.Spans {
		if b.Spans[i].Attributes == nil {
			b.Spans[i].Attributes = map[string]string{}
		}
		b.Spans[i].Attributes["organization.id"] = testOrgID
	}
	for i := range b.Events {
		if b.Events[i].Attributes == nil {
			b.Events[i].Attributes = map[string]string{}
		}
		b.Events[i].Attributes["organization.id"] = testOrgID
	}
	if err := e.p.Write(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := e.w.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

func (e *env) report(t *testing.T, q ledger.Query) ledger.Report {
	t.Helper()
	rep, err := e.w.Report(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

var allTime = ledger.Query{From: time.Unix(1, 0), To: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}

// Phase-1 acceptance 1 (WS3 part): the price-table figure for a Claude
// Code session with two subagents matches the runtime's own cost_usd within
// 1%, every call is counted once, and every row carries the billing
// account hashed from organization.id.
func TestAcceptance1_PriceTableMatchesRuntimeEstimate(t *testing.T) {
	e := newEnv(t, "")
	e.replayWithOrg(t, testfixtures.ClaudeCodeTwoSubagents)
	ctx := context.Background()
	rows, err := e.st.EffectiveLedger(ctx, store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no ledger rows")
	}
	accts, _ := e.st.BillingAccounts(ctx)
	if len(accts) != 1 {
		t.Fatalf("accounts = %d, want 1", len(accts))
	}
	runs := map[string]bool{}
	for _, r := range rows {
		if r.BillingModel != model.BillingMetered || r.Source == "unpriced" {
			t.Errorf("row %s: %s %s", r.ID, r.BillingModel, r.Source)
		}
		if r.BillingAccountID != accts[0].ID {
			t.Errorf("row %s: account %q, want %q", r.ID, r.BillingAccountID, accts[0].ID)
		}
		if !r.HasEstimate || r.RunID == "" {
			t.Errorf("row %s: estimate=%v run=%q", r.ID, r.HasEstimate, r.RunID)
		}
		runs[r.RunID] = true
	}
	if len(runs) != 3 {
		t.Errorf("rows span %d runs, want 3 (root + two subagents)", len(runs))
	}
	rep := e.report(t, allTime)
	tot := rep.Totals
	if tot.RuntimeEstimateUSD <= 0 || math.Abs(tot.MeteredUSD-tot.RuntimeEstimateUSD)/tot.RuntimeEstimateUSD > 0.01 {
		t.Errorf("price table $%.6f vs runtime $%.6f: off by more than 1%%", tot.MeteredUSD, tot.RuntimeEstimateUSD)
	}
	if !near(tot.EstimateDeltaUSD, tot.PricedUSD-tot.RuntimeEstimateUSD, 1e-12) || tot.Calls != len(rows) {
		t.Errorf("totals %+v", tot)
	}
	// The run roll-up equals the assembler's runtime-estimate roll-up.
	roots, _ := e.st.ListRuns(ctx, store.RunFilter{RootsOnly: true})
	if len(roots) != 1 || !near(roots[0].TreeUsage.CostUSD, tot.RuntimeEstimateUSD, 1e-9) {
		t.Errorf("tree cost %v vs ledger estimates %v", roots[0].TreeUsage.CostUSD, tot.RuntimeEstimateUSD)
	}
	byRoot := e.report(t, ledger.Query{GroupBy: []string{ledger.ByRoot}, From: allTime.From, To: allTime.To})
	if len(byRoot.Groups) != 1 || byRoot.Groups[0].Key["root"] != roots[0].ID {
		t.Errorf("by root: %+v", byRoot.Groups)
	}
	byAgent := e.report(t, ledger.Query{GroupBy: []string{ledger.ByAgent}, From: allTime.From, To: allTime.To})
	if len(byAgent.Groups) < 2 {
		t.Errorf("by agent: %+v", byAgent.Groups)
	}

	// Idempotent: replaying and re-writing appends nothing.
	before := countRows(t, e.st.DB())
	e.replayWithOrg(t, testfixtures.ClaudeCodeTwoSubagents)
	e.replay(t, testfixtures.ClaudeCodeTwoSubagents)
	if err := e.w.Backfill(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if after := countRows(t, e.st.DB()); after != before {
		t.Errorf("rewrite appended rows: %d -> %d", before, after)
	}
	assertNotInDB(t, e.st.DB(), testOrgID)
}

func countRows(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM cost_records`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Changing an account to a subscription plan re-evaluates its rows as
// corrections: nothing is updated in place, the effective rows move to the
// subscription model, and the API-equivalent value is kept apart from
// spend.
func TestAccountKindChangeAppendsCorrections(t *testing.T) {
	e := newEnv(t, `{"plans":[{"id":"claude-max","price_usd":100,"windows":[{"name":"five_hour","unit":"percent"}]}]}`)
	e.replayWithOrg(t, testfixtures.ClaudeCodeTwoSubagents)
	ctx := context.Background()
	before := countRows(t, e.st.DB())
	metered := e.report(t, allTime).Totals.MeteredUSD
	accts, _ := e.st.BillingAccounts(ctx)
	kind, plan := model.BillingKindSubscriptionPlan, "claude-max"
	if err := e.st.UpdateBillingAccount(ctx, accts[0].ID, store.BillingAccountPatch{Kind: &kind, Plan: &plan}); err != nil {
		t.Fatal(err)
	}
	if err := e.w.MarkAllDirty(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := e.w.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if after := countRows(t, e.st.DB()); after != 2*before {
		t.Fatalf("rows %d -> %d, want one correction per row", before, after)
	}
	rows, _ := e.st.EffectiveLedger(ctx, store.LedgerFilter{})
	for _, r := range rows {
		if r.BillingModel != model.BillingSubscription || r.Corrects == "" || r.AmountUSD != 0 {
			t.Fatalf("effective row not corrected: %+v", r)
		}
		h, err := e.st.LedgerHistory(ctx, r.LedgerKey)
		if err != nil || len(h) != 2 || h[1].Corrects != h[0].ID {
			t.Fatalf("history %v %+v", err, h)
		}
	}
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rep := e.report(t, ledger.Query{From: day, To: day.AddDate(0, 1, 0), GroupBy: []string{ledger.ByBillingModel}})
	tot := rep.Totals
	if tot.MeteredUSD != 0 || !near(tot.APIEquivalentUSD, metered, 1e-12) {
		t.Errorf("after correction: %+v (metered before %v)", tot, metered)
	}
	if len(rep.Subscriptions) != 1 || !near(rep.Subscriptions[0].AmortisedUSD, 100, 1e-9) ||
		!near(rep.Subscriptions[0].AllocatedUSD, 100, 1e-9) || !near(tot.SpendUSD, 100, 1e-9) {
		t.Errorf("subscription %+v spend %v", rep.Subscriptions, tot.SpendUSD)
	}
	// Spend never includes the API-equivalent value.
	if near(tot.SpendUSD, 100+tot.APIEquivalentUSD, 1e-12) {
		t.Error("API-equivalent value summed into spend")
	}
	// A second rewrite is a no-op.
	if err := e.w.Backfill(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, e.st.DB()); n != 2*before {
		t.Errorf("second rewrite appended rows: %d", n)
	}
}

const copilotCfg = `{
 "plans": [{"id":"copilot-pro","provider":"github-copilot","price_usd":10,
   "windows":[{"name":"monthly","unit":"ai-credits","limit":300}]}],
 "accounts": [{"key":"copilot-seat","provider":"github-copilot","kind":"seat","label":"Copilot seat",
   "plan":"copilot-pro","identifiers":[{"type":"github.org","value":"example-org-raw-id"}],
   "match":{"runtimes":["copilot-cli"]}, "cost_center":"Platform"}],
 "cost_centers": [{"name":"Research","agents":["main"]}]
}`

// Copilot: no account id in telemetry, so the configured seat takes the
// calls; AI credits = Σ chat nano_aiu / 1e9 = 3.33 (spike finding 4)
// count against the monthly allowance; the seat price is amortised.
func TestCopilotSeatCreditsAndWindow(t *testing.T) {
	e := newEnv(t, copilotCfg)
	e.replay(t, testfixtures.CopilotTaskSubagent)
	ctx := context.Background()
	seat := e.decl[0].Account.ID
	rows, _ := e.st.EffectiveLedger(ctx, store.LedgerFilter{})
	var credits float64
	for _, r := range rows {
		if r.BillingModel != model.BillingSubscription || r.BillingAccountID != seat || r.AmountUSD != 0 {
			t.Errorf("row %+v", r)
		}
		if r.PlanUnit == cost.UnitAICredits {
			credits += r.PlanUnits
		}
	}
	if !near(credits, 3.33, 0.005) {
		t.Errorf("credits = %.4f, want 3.33", credits)
	}
	start := rows[0].Start
	ws, err := ledger.PlanWindows(ctx, e.st, e.st, e.w.Config, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 1 || ws[0].Window != "monthly" || !near(ws[0].Used, credits, 1e-9) || !near(ws[0].UsedRatio, credits/300, 1e-12) ||
		ws[0].Account != "Copilot seat" {
		t.Errorf("windows %+v", ws)
	}
	// Cost centres: the agent rule (main → Research) beats the account
	// rule (seat → Platform) for main-agent calls.
	ccRep := e.report(t, ledger.Query{GroupBy: []string{ledger.ByCostCenter}, From: allTime.From, To: allTime.To})
	got := map[string]bool{}
	for _, g := range ccRep.Groups {
		got[g.Key["cost_center"]] = true
	}
	if !got["Research"] || !got["Platform"] {
		t.Errorf("cost centres %v", got)
	}
	// The raw org id from config is never stored.
	assertNotInDB(t, e.st.DB(), "example-org-raw-id")
}

func assertNotInDB(t *testing.T, db *sql.DB, needle string) {
	t.Helper()
	tables := []string{"cost_records", "billing_accounts", "billing_account_identifiers", "plan_window_samples", "cost_center_rules", "spans", "events"}
	for _, tb := range tables {
		rows, err := db.Query(`SELECT * FROM ` + tb)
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
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				var s string
				switch x := v.(type) {
				case string:
					s = x
				case []byte:
					s = string(x)
				}
				if strings.Contains(s, needle) {
					t.Errorf("%s contains %q", tb, needle)
				}
			}
		}
		rows.Close()
	}
}

// localEnergyCfg: one host, 300 W component power, PSU 0.9, $0.20/kWh,
// serving the "qwen*" models.
const localEnergyCfg = `{
 "tariffs": {"flat": {"usd_per_kwh": 0.20}},
 "hosts": [{"name":"gpu-box","tariff":"flat","psu_efficiency":0.9,"models":["qwen*"],
   "power":[{"name":"gpu_power_watts","labels":{"endpoint":"gpu-box"}}]}],
 "energy_window": "1h"
}`

func powerBatch(t0 time.Time, watts float64, until time.Duration) model.Batch {
	var b model.Batch
	for d := time.Duration(0); d <= until; d += 5 * time.Minute {
		b.Metrics = append(b.Metrics, model.MetricPoint{Name: "gpu_power_watts", Runtime: "scrape", Time: t0.Add(d), Value: watts,
			Labels: map[string]string{"endpoint": "gpu-box"}})
	}
	return b
}

func localCall(id string, start time.Time, dur time.Duration, gen int64) model.Span {
	return model.Span{TraceID: "t-" + id, SpanID: "s-" + id, Name: "chat qwen3", Kind: model.KindChat, Runtime: "custom",
		SessionID: "sess-" + id, Model: "qwen3-coder", Start: start, End: start.Add(dur),
		Usage: model.Usage{OutputTokens: gen, Reported: true}}
}

// Phase-1 acceptance 6, end to end: scraped power → energy → per-call split
// 3:1 with the idle bucket kept separate, through the ledger.
func TestAcceptance6_EnergyLedger(t *testing.T) {
	for _, tc := range []struct {
		name         string
		dur          time.Duration
		wantA, wantB float64
		wantIdle     float64
	}{
		{"busy whole hour", time.Hour, 0.05, 0.05 / 3, 0},
		{"busy 45 of 60 minutes", 45 * time.Minute, 0.0375, 0.0125, 0.0667 / 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, localEnergyCfg)
			ctx := context.Background()
			t0 := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
			b := powerBatch(t0, 300, time.Hour)
			b.Spans = []model.Span{localCall("a", t0, tc.dur, 300), localCall("b", t0, tc.dur, 100)}
			if err := e.p.Write(ctx, b); err != nil {
				t.Fatal(err)
			}
			if err := e.w.Flush(ctx); err != nil {
				t.Fatal(err)
			}
			att, err := e.w.SettleHost(ctx, "gpu-box", t0, t0.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if !near(att.Total.USD, 0.0667, 0.00005) || !near(att.Total.KWh, 0.3/0.9, 1e-9) {
				t.Fatalf("total %+v", att.Total)
			}
			if !near(att.Idle.USD, tc.wantIdle, 0.00005) {
				t.Errorf("idle %v, want %v", att.Idle.USD, tc.wantIdle)
			}
			rep := e.report(t, ledger.Query{GroupBy: []string{ledger.BySession}, From: t0, To: t0.Add(time.Hour)})
			got := map[string]float64{}
			for _, g := range rep.Groups {
				got[g.Key["session"]] = g.ComputeUSD
			}
			if !near(got["sess-a"], tc.wantA, 0.00005) || !near(got["sess-b"], tc.wantB, 0.00005) {
				t.Errorf("split %v", got)
			}
			if !near(got["sess-a"]/got["sess-b"], 3, 1e-9) {
				t.Errorf("ratio %v", got["sess-a"]/got["sess-b"])
			}
			if len(rep.Idle) != 1 || !near(rep.Idle[0].USD, tc.wantIdle, 0.00005) {
				t.Errorf("idle bucket %+v", rep.Idle)
			}
			if !near(rep.Totals.ComputeUSD, 0.0667, 0.00005) {
				t.Errorf("total compute %v", rep.Totals.ComputeUSD)
			}
			// Settling again with no new data appends nothing.
			n := countRows(t, e.st.DB())
			if _, err := e.w.SettleHost(ctx, "gpu-box", t0, t0.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if countRows(t, e.st.DB()) != n {
				t.Error("re-settle appended rows")
			}
		})
	}
}

// Late power data for a settled window produces corrections, and the
// cursor-driven SettleEnergy covers complete windows only.
func TestSettleEnergyCursorAndLateData(t *testing.T) {
	e := newEnv(t, localEnergyCfg)
	ctx := context.Background()
	t0 := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	b := powerBatch(t0, 300, 30*time.Minute)
	b.Spans = []model.Span{localCall("a", t0, time.Hour, 300)}
	if err := e.p.Write(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := e.w.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetLedgerCursor(ctx, "energy:gpu-box", t0); err != nil {
		t.Fatal(err)
	}
	e.w.Now = func() time.Time { return t0.Add(time.Hour + 5*time.Minute) }
	if err := e.w.SettleEnergy(ctx); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.st.LedgerCursor(ctx, "energy:gpu-box")
	if !cur.Equal(t0.Add(time.Hour)) {
		t.Fatalf("cursor %v", cur)
	}
	first := e.report(t, ledger.Query{From: t0, To: t0.Add(time.Hour)}).Totals.ComputeUSD
	if !near(first, 0.0667/2, 0.00005) {
		t.Fatalf("half hour of power: %v", first)
	}
	// The second half hour's scrapes arrive late.
	late := powerBatch(t0.Add(35*time.Minute), 300, 25*time.Minute)
	if err := e.p.Write(ctx, late); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.SettleHost(ctx, "gpu-box", t0, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rep := e.report(t, ledger.Query{From: t0, To: t0.Add(time.Hour)})
	if !near(rep.Totals.ComputeUSD, 0.0667, 0.00005) {
		t.Errorf("after late data: %v", rep.Totals.ComputeUSD)
	}
	var corr int
	if err := e.st.DB().QueryRow(`SELECT COUNT(*) FROM cost_records WHERE corrects != ''`).Scan(&corr); err != nil {
		t.Fatal(err)
	}
	if corr == 0 {
		t.Error("late data produced no correction rows")
	}
}

// Merged accounts roll up under the surviving account.
func TestMergedAccountsRollUp(t *testing.T) {
	e := newEnv(t, `{"accounts":[{"key":"work","label":"Work Team API","kind":"metered-api"}]}`)
	e.replayWithOrg(t, testfixtures.ClaudeCodeTwoSubagents)
	ctx := context.Background()
	accts, _ := e.st.BillingAccounts(ctx)
	var discovered string
	for _, a := range accts {
		if a.Label == "" {
			discovered = a.ID
		}
	}
	if err := e.st.MergeBillingAccount(ctx, discovered, e.decl[0].Account.ID); err != nil {
		t.Fatal(err)
	}
	rep := e.report(t, ledger.Query{GroupBy: []string{ledger.ByBillingAccount}, From: allTime.From, To: allTime.To})
	if len(rep.Groups) != 1 || rep.Groups[0].Key["billing_account"] != "Work Team API" {
		t.Errorf("groups %+v", rep.Groups)
	}
	if err := e.st.MergeBillingAccount(ctx, e.decl[0].Account.ID, discovered); err == nil {
		t.Error("cycle accepted")
	}
}

// Without a configured seat, Copilot calls are still subscription usage
// (API-equivalent value only), never metered spend.
func TestCopilotUnconfiguredIsNotMetered(t *testing.T) {
	e := newEnv(t, "")
	e.replay(t, testfixtures.CopilotTaskSubagent)
	tot := e.report(t, allTime).Totals
	if tot.MeteredUSD != 0 || tot.SpendUSD != 0 || tot.APIEquivalentUSD <= 0 || !near(tot.PlanUnits[cost.UnitAICredits], 3.33, 0.005) {
		t.Errorf("totals %+v", tot)
	}
}

// Calls counts a model call once when it is both a span and an event, and
// takes the runtime estimate from the event.
func TestCallsDedupeSpanAndEvent(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	spans := []model.Span{
		{TraceID: "t", SpanID: "turn", Kind: model.KindInvokeAgent, Runtime: "claude-code", SessionID: "s", Start: t0, End: t0.Add(time.Minute)},
		{TraceID: "t", SpanID: "c1", ParentSpanID: "turn", Kind: model.KindChat, Runtime: "claude-code", SessionID: "s", Model: "m",
			Start: t0, End: t0.Add(10 * time.Second), Usage: model.Usage{InputTokens: 10, OutputTokens: 5, Reported: true},
			Attributes: map[string]string{"request_id": "r1"}},
	}
	events := []model.Event{
		{Name: "claude_code.api_request", Runtime: "claude-code", SessionID: "s", Model: "m", Time: t0.Add(10 * time.Second),
			Usage:      model.Usage{InputTokens: 10, OutputTokens: 5, CostUSD: 0.5, Reported: true},
			Attributes: map[string]string{"request_id": "r1", "cost_usd": "0.5", "prompt.id": "p1"}},
		{Name: "claude_code.api_request", Runtime: "claude-code", SessionID: "s", Model: "m", Time: t0.Add(time.Minute),
			Usage:      model.Usage{InputTokens: 1, Reported: true},
			Attributes: map[string]string{"request_id": "r2", "duration_ms": "2000", "prompt.id": "p1"}},
	}
	calls := ledger.Calls(spans, events, []string{"e1", "e2"}, map[string]string{"t/c1": "run_a"}, map[string]string{"e2": "run_a"})
	if len(calls) != 2 {
		t.Fatalf("calls %+v", calls)
	}
	c := calls[0]
	if c.Key != "req:r1" || c.TurnID != "turn" || !c.HasEstimate || c.EstimateUSD != 0.5 || c.RunID != "run_a" || c.Usage.CostUSD != 0 {
		t.Errorf("call 1 %+v", c)
	}
	if c2 := calls[1]; c2.TurnID != "prompt:p1" || !c2.Start.Equal(t0.Add(58*time.Second)) || c2.HasEstimate {
		t.Errorf("call 2 %+v", c2)
	}
}

// Idle rows stay out of per-agent groups but join host/billing-model ones.
func TestRollupIdleBucket(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []model.CostRecord{
		{BillingModel: model.BillingCompute, AmountUSD: 3, KWh: 1, Host: "h", RunID: "r", AgentName: "a", Unit: "kWh", Start: t0},
		{BillingModel: model.BillingCompute, AmountUSD: 1, KWh: 0.5, Host: "h", Bucket: model.BucketIdle, Unit: "kWh", Start: t0},
		{BillingModel: model.BillingMetered, AmountUSD: 2, RunID: "r", AgentName: "a", Unit: "tokens", Start: t0},
	}
	byAgent, err := ledger.Rollup(rows, ledger.RollupInput{}, ledger.Query{GroupBy: []string{ledger.ByAgent}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byAgent.Groups) != 1 || byAgent.Groups[0].SpendUSD != 5 || byAgent.Totals.SpendUSD != 6 ||
		len(byAgent.Idle) != 1 || byAgent.Idle[0].USD != 1 {
		t.Errorf("by agent %+v idle %+v totals %+v", byAgent.Groups, byAgent.Idle, byAgent.Totals)
	}
	byHost, _ := ledger.Rollup(rows, ledger.RollupInput{}, ledger.Query{GroupBy: []string{ledger.ByHost, ledger.ByBillingModel}})
	var hostCompute float64
	for _, g := range byHost.Groups {
		if g.Key["host"] == "h" {
			hostCompute += g.ComputeUSD
		}
	}
	if hostCompute != 4 {
		t.Errorf("host compute %v, want idle included", hostCompute)
	}
}

// A source with its own turn ids (Ligus: swarmwatch.turn.id = message id)
// gets cost rows keyed by the run graph's turn id, not the span id, so
// cost-by-turn joins the turns table without going through ligus_turns.
func TestCallsTurnIDFollowsRunGraph(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	spans := []model.Span{
		{TraceID: "t", SpanID: "aaaa", Kind: model.KindInvokeAgent, Runtime: "ligus", SessionID: "s", Start: t0, End: t0.Add(time.Minute),
			Attributes: map[string]string{rungraph.AttrTurnID: "msg-1"}},
		{TraceID: "t", SpanID: "c1", ParentSpanID: "aaaa", Kind: model.KindChat, Runtime: "ligus", SessionID: "s", Model: "m",
			Start: t0, End: t0.Add(time.Second), Usage: model.Usage{InputTokens: 10, Reported: true}},
		{TraceID: "t", SpanID: "bbbb", Kind: model.KindInvokeAgent, Runtime: "ligus", SessionID: "s", Start: t0, End: t0.Add(time.Minute)},
		{TraceID: "t", SpanID: "c2", ParentSpanID: "bbbb", Kind: model.KindChat, Runtime: "ligus", SessionID: "s", Model: "m",
			Start: t0.Add(time.Second), End: t0.Add(2 * time.Second), Usage: model.Usage{InputTokens: 5, Reported: true}},
	}
	res := rungraph.Assemble(spans, nil)
	turnIDs := map[string]bool{}
	for _, tr := range res.Turns {
		turnIDs[tr.ID] = true
	}
	calls := ledger.Calls(spans, nil, nil, res.SpanRun, nil)
	if len(calls) != 2 {
		t.Fatalf("calls %+v", calls)
	}
	if calls[0].TurnID != "msg-1" || calls[1].TurnID != "bbbb" {
		t.Errorf("turn ids %q %q", calls[0].TurnID, calls[1].TurnID)
	}
	for _, c := range calls {
		if !turnIDs[c.TurnID] {
			t.Errorf("cost turn %q is not a run-graph turn (have %v)", c.TurnID, turnIDs)
		}
	}
}

// Codex and Gemini CLI report usage on their own events; each is a call.
func TestCallsFromOtherRuntimeEvents(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	events := []model.Event{
		{Name: "codex.sse_event", Runtime: "codex", SessionID: "s", Model: "gpt-5", Time: t0,
			Usage: model.Usage{InputTokens: 10, OutputTokens: 5, Reported: true}},
		{Name: "gemini_cli.api_response", Runtime: "gemini-cli", SessionID: "s", Model: "gemini-2.5-pro", Time: t0.Add(time.Second),
			Usage: model.Usage{InputTokens: 7, OutputTokens: 3, Reported: true}},
		{Name: "codex.websocket_request", Runtime: "codex", SessionID: "s", Time: t0.Add(2 * time.Second)},
	}
	calls := ledger.Calls(nil, events, []string{"e1", "e2", "e3"}, nil, map[string]string{"e1": "r", "e2": "r", "e3": "r"})
	if len(calls) != 2 || calls[0].Usage.OutputTokens != 5 || calls[1].Model != "gemini-2.5-pro" {
		t.Errorf("calls %+v", calls)
	}
}
