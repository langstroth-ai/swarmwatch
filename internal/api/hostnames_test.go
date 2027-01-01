package api_test

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// withAttrs sets extra resource attributes on every span of a turn.
func withAttrs(spans []model.Span, extra map[string]string) []model.Span {
	for i := range spans {
		for k, v := range extra {
			spans[i].Attributes[k] = v
		}
	}
	return spans
}

// One machine reported under two names (the OS hostname before env set a
// friendly one, and the friendly name), plus a sender known only by its
// token: the Hosts page shows two rows, each labelled with how its name was
// decided, and a host filter on the display name finds every run.
func TestHostNamesSourcesAndAliases(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := pipeline.New(st, redact.Policy{Salt: "test"}, nil)
	now := time.Now().UTC().Truncate(time.Second)
	var b model.Batch
	// Before the alias existed: stored under the raw OS hostname.
	b.Spans = append(b.Spans, agentTurn("codex", "s-old", "t1", "MacBook-Air-3", now.Add(-40*time.Minute))...)
	// After: the receiver renamed it by alias.
	b.Spans = append(b.Spans, withAttrs(agentTurn("codex", "s-new", "t2", "MacBook-Air-3", now.Add(-30*time.Minute)),
		map[string]string{hostattr.AttrChosen: "work-laptop", hostattr.AttrSource: hostattr.SourceAlias})...)
	// env set the friendly name; the runtime's own host.name differs.
	b.Spans = append(b.Spans, withAttrs(agentTurn("claude-code", "s-env", "t3", "MacBook-Air-3", now.Add(-20*time.Minute)),
		map[string]string{hostattr.AttrChosen: "work-laptop", hostattr.AttrSource: hostattr.SourceSender})...)
	// No name in the records: the token declared it.
	b.Spans = append(b.Spans, withAttrs(agentTurn("copilot-cli", "s-ci", "t4", "ci-runner", now.Add(-10*time.Minute)),
		map[string]string{hostattr.AttrSource: hostattr.SourceToken})...)
	if err := p.Write(ctx, b); err != nil {
		t.Fatal(err)
	}
	cfg, err := hostattr.New(map[string]string{"ci": "ci-runner"}, map[string][]string{"work-laptop": {"MacBook-Air-3"}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&api.Server{Store: st, Version: "test", Hosts: cfg}).Handler())
	t.Cleanup(srv.Close)

	var resp struct{ Hosts []api.HostView }
	if code := get(t, srv, "/api/v1/hosts", &resp); code != 200 || len(resp.Hosts) != 2 {
		t.Fatalf("hosts: %d %+v", code, resp.Hosts)
	}
	by := map[string]api.HostView{}
	for _, h := range resp.Hosts {
		by[h.Host] = h
	}
	mac := by["work-laptop"]
	if mac.RunCount != 3 || mac.Source != model.HostSourceAlias || !slices.Equal(mac.Aliases, []string{"MacBook-Air-3"}) {
		t.Errorf("mac row: runs %d source %q aliases %v", mac.RunCount, mac.Source, mac.Aliases)
	}
	if ci := by["ci-runner"]; ci.RunCount != 1 || ci.Source != model.HostSourceToken || len(ci.Aliases) != 0 {
		t.Errorf("ci row: %+v", ci)
	}

	var list struct{ Runs []store.RunSummary }
	if code := get(t, srv, "/api/v1/runs?roots=1&host=work-laptop", &list); code != 200 || len(list.Runs) != 3 {
		t.Fatalf("host filter by display name: %d %d runs", code, len(list.Runs))
	}
	src := map[string]string{}
	for _, r := range list.Runs {
		src[r.SessionID] = r.Host + "/" + r.HostSource
	}
	if src["s-old"] != "MacBook-Air-3/sender" || src["s-new"] != "work-laptop/alias" || src["s-env"] != "work-laptop/sender" {
		t.Errorf("run hosts and sources: %v", src)
	}
	var turns struct{ Turns []model.Turn }
	if code := get(t, srv, "/api/v1/turns?host=MacBook-Air-3", &turns); code != 200 || len(turns.Turns) != 3 {
		t.Fatalf("turn filter by alias: %d %d", code, len(turns.Turns))
	}
	turns.Turns = nil
	if code := get(t, srv, "/api/v1/turns?host=ci-runner", &turns); code != 200 || len(turns.Turns) != 1 || turns.Turns[0].HostSource != model.HostSourceToken {
		t.Fatalf("token turn: %d %+v", code, turns.Turns)
	}
}

// Without a config, names fold only by case and domain, and a row lists the
// other spellings it folded.
func TestBuildHostsListsFoldedNames(t *testing.T) {
	now := time.Now()
	hs := api.BuildHosts(api.HostsInput{Now: now, Runs: []model.Run{
		{ID: "a", Runtime: "codex", Host: "box", HostSource: model.HostSourceSender, Start: now},
		{ID: "b", Runtime: "codex", Host: "Box.local", Start: now.Add(-time.Minute)},
		{ID: "c", Runtime: "codex", Host: "edge", HostSource: model.HostSourceToken, Start: now},
	}})
	by := map[string]api.HostView{}
	for _, h := range hs {
		by[h.Host] = h
	}
	if b := by["box"]; b.RunCount != 2 || b.Source != model.HostSourceSender || !slices.Equal(b.Aliases, []string{"Box.local"}) {
		t.Errorf("box: %+v", b)
	}
	if e := by["edge"]; e.Source != model.HostSourceToken {
		t.Errorf("edge: %+v", e)
	}
}
