package ligus_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ligus"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// The fixture exports (testdata/ligus) use raw ids starting ca1a0000 for
// every Ligus identity (workspace hash, agents, devices, hosts, lease
// holder), so a store scan can prove none survives; chat, message,
// proposal and workflow ids are kept as they are.
const (
	rawWorkspace = "ca1a0000ffff0001"
	rawAgentA    = "ca1a0000-0000-4000-8000-0000000000a1"
	rawAgentB    = "ca1a0000-0000-4000-8000-0000000000a2"
	rawDevice1   = "ca1a0000beef0001"
	rawWorker    = "ca1a0000beef0002"
	chat         = "c0000000-0000-4000-8000-000000000001"
	r1           = "20000000-0000-4000-8000-000000000001"
	r2           = "20000000-0000-4000-8000-000000000002"
	r3           = "20000000-0000-4000-8000-000000000003"
	r4           = "20000000-0000-4000-8000-000000000004"
	p1           = "30000000-0000-4000-8000-000000000001"
	w1           = "40000000-0000-4000-8000-000000000001"
	salt         = "test"
)

var key = ligus.IdentKey(salt)

func pid(raw string) string { return ligus.PseudoID(key, raw) }

func ms(h, m int) time.Time { return time.Date(2026, 1, 10, h, m, 0, 0, time.UTC) }

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(testfixtures.Path("ligus", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type recorder struct {
	inner ligus.Writer
	batch model.Batch
}

func (r *recorder) Write(ctx context.Context, b model.Batch) error {
	r.batch.Spans = append(r.batch.Spans, b.Spans...)
	r.batch.Events = append(r.batch.Events, b.Events...)
	return r.inner.Write(ctx, b)
}

func (r *recorder) events(name string) []model.Event {
	var out []model.Event
	for _, e := range r.batch.Events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

func (r *recorder) names() []string {
	var out []string
	for _, e := range r.batch.Events {
		out = append(out, e.Name)
	}
	return out
}

func newExporter(t *testing.T, st *sqlite.Store, src ligus.Source, now *time.Time) (*ligus.Exporter, *recorder) {
	t.Helper()
	rec := &recorder{inner: pipeline.New(st, redact.Policy{Salt: salt}, nil)}
	return &ligus.Exporter{
		Source: src, Out: rec, Store: st, Runs: st,
		Mapper: ligus.NewMapper(ligus.MapperConfig{HashKey: key}),
		Now:    func() time.Time { return *now },
	}, rec
}

func openStore(t *testing.T, dir string) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(dir, "swarmwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestDecodeFactFailsClosed(t *testing.T) {
	if _, err := ligus.DecodeFact([]byte(`{"schema":"ligus.facts.v2","seq":1,"timeUnixMs":1,"kind":"turn","attributes":{}}`)); !errors.Is(err, ligus.ErrUnknownSchema) {
		t.Errorf("v2 schema: %v", err)
	}
	if _, err := ligus.DecodeFact([]byte(`{"seq":1,"kind":"turn"}`)); !errors.Is(err, ligus.ErrUnknownSchema) {
		t.Errorf("no schema: %v", err)
	}
	if _, err := ligus.DecodeFact([]byte(`not json`)); err == nil {
		t.Error("garbage decoded")
	}
	f, err := ligus.DecodeFact([]byte(`{"schema":"ligus.facts.v1","seq":3,"timeUnixMs":1768046400000,"kind":"cursor","attributes":{"ligus.cursor":"c1.1.2.3"}}`))
	if err != nil || f.Seq != 3 || !f.At().Equal(ms(12, 0)) {
		t.Errorf("%+v %v", f, err)
	}
}

// Two exports appended to one file, read as they arrive: the second read
// resumes at the byte offset and records the export's cursor; state facts
// become rows and lifecycle events, measurement facts time and tag turns,
// and an agent missing from a newer roster is removed.
func TestExporterFactsEndToEnd(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	if err := os.WriteFile(path, fixture(t, "facts-export-1.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := ms(12, 0)
	x, rec := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	n, err := x.Step(ctx)
	if err != nil || n != 16 {
		t.Fatalf("step 1: %d %v", n, err)
	}
	if x.Position().Cursor != "c1.0.6.40" || x.Position().Offset == 0 {
		t.Errorf("position %+v", x.Position())
	}
	ws := pid(rawWorkspace)
	turns, _ := st.LigusTurns(ctx, store.LigusFilter{})
	byID := map[string]store.LigusTurn{}
	for _, tr := range turns {
		byID[tr.MessageID] = tr
	}
	if tr := byID[r1]; tr.Outcome != model.OutcomeSuccess || tr.AgentID != pid(rawAgentA) || tr.WorkspaceID != ws ||
		tr.HostID != pid(rawDevice1) || tr.BodyLen != 120 || tr.ToolCalls != 2 || tr.CompletedAt.IsZero() || tr.RunID != ligus.RunIDFor(chat, pid(rawAgentA)) {
		t.Errorf("r1 %+v", tr)
	}
	if tr := byID[r2]; tr.Outcome != "" || !tr.Streaming || tr.FirstChunk.IsZero() {
		t.Errorf("r2 in flight %+v", tr)
	}
	if tr := byID[r3]; tr.Outcome != model.OutcomeEmpty || tr.AgentID != "" || tr.AgentName != ligus.PrimaryAgent {
		t.Errorf("r3 %+v", tr)
	}
	if q, ok := ligus.QueueTime(byID[r1]); !ok || q != 10*time.Second {
		t.Errorf("queue %v %v", q, ok)
	}
	props, _ := st.LigusProposals(ctx, store.LigusFilter{})
	if len(props) != 1 || props[0].Status != ligus.ProposalOpen || props[0].Revises != 1 || props[0].DiffAdded != 10 || props[0].ChangedFiles != 2 {
		t.Fatalf("proposals %+v", props)
	}
	runs, _ := st.LigusWorkflowRuns(ctx, store.LigusFilter{})
	if len(runs) != 1 || runs[0].Status != "awaitingGate" || runs[0].Name != "workflow-50000000" {
		t.Fatalf("runs %+v", runs)
	}
	stages, _ := st.LigusStageRuns(ctx, w1)
	if len(stages) != 3 {
		t.Fatalf("stages %+v", stages)
	}
	stalls := ligus.Stalls(stages, ms(13, 0), 30*time.Minute)
	if len(stalls) != 1 || stalls[0].NodeID != "review" || stalls[0].ProposalID != p1 {
		t.Errorf("stalls %+v", stalls)
	}
	agents, _ := st.LigusAgents(ctx, ws)
	if len(agents) != 2 {
		t.Fatalf("agents %+v", agents)
	}
	edges, _ := st.LigusEdgeHints(ctx)
	kinds := map[model.EdgeKind]int{}
	for _, e := range edges {
		kinds[e.Kind]++
	}
	if kinds[model.EdgeHandoff] != 1 || kinds[model.EdgeGate] != 1 || kinds[model.EdgeStage] != 2 {
		t.Errorf("edges %v", kinds)
	}
	if len(rec.events(ligus.EventProposalCreated)) != 1 || len(rec.events(ligus.EventProposalRevise)) != 1 ||
		len(rec.events(ligus.EventCoordHeartbeat)) != 1 || len(rec.events(ligus.EventGuardDecision)) != 1 {
		t.Errorf("events %v", rec.names())
	}

	// The second export arrives.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(fixture(t, "facts-export-2.jsonl"))
	f.Close()
	rec.batch = model.Batch{}
	now = ms(12, 10)
	if n, err := x.Step(ctx); err != nil || n != 17 {
		t.Fatalf("step 2: %d %v", n, err)
	}
	if x.Position().Cursor != "c1.3.6.55" {
		t.Errorf("cursor %+v", x.Position())
	}
	turns, _ = st.LigusTurns(ctx, store.LigusFilter{})
	for _, tr := range turns {
		byID[tr.MessageID] = tr
	}
	if tr := byID[r2]; tr.Outcome != model.OutcomeSuccess || !tr.CompletedAt.Equal(ms(12, 0)) || tr.BodyLen != 300 {
		t.Errorf("r2 finished %+v", tr)
	}
	var tagged bool
	for _, e := range rec.events(ligus.EventTurnCompleted) {
		if e.Attributes[ligus.AttrTurnID] == r2 && e.Attributes[ligus.AttrTaskClass] == "bugfix" && e.Attributes[ligus.AttrExperimentArm] == "shadow" {
			tagged = true
		}
	}
	if !tagged {
		t.Errorf("r2 completion lacks its measured tags: %+v", rec.events(ligus.EventTurnCompleted))
	}
	props, _ = st.LigusProposals(ctx, store.LigusFilter{})
	if p := props[0]; p.Status != ligus.ProposalApplied || p.Approvals != 1 || !p.DecidedAt.Equal(ms(12, 10)) || !p.AppliedAt.Equal(ms(12, 10)) {
		t.Errorf("proposal %+v", p)
	}
	if len(rec.events(ligus.EventProposalVoted)) != 1 || len(rec.events(ligus.EventProposalApplied)) != 1 {
		t.Errorf("proposal events %v", rec.names())
	}
	runs, _ = st.LigusWorkflowRuns(ctx, store.LigusFilter{})
	if runs[0].Status != "completed" || !runs[0].EndedAt.Equal(ms(12, 8)) {
		t.Errorf("run %+v", runs[0])
	}
	agents, _ = st.LigusAgents(ctx, ws)
	for _, a := range agents {
		if (a.ID == pid(rawAgentB)) != a.Removed {
			t.Errorf("agent %+v", a)
		}
	}
	if len(rec.events(ligus.EventLeaseReleased)) != 1 || len(rec.events(ligus.EventTouch)) != 1 || len(rec.events(ligus.EventRouteStop)) != 1 {
		t.Errorf("flow/lease events %v", rec.names())
	}

	// Nothing new: the read commits nothing and changes nothing.
	if n, err := x.Step(ctx); err != nil || n != 0 {
		t.Fatalf("step 3: %d %v", n, err)
	}
	// r4 stopped growing at 12:00: abandoned once StaleAfter passes.
	now = ms(12, 30)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	turns, _ = st.LigusTurns(ctx, store.LigusFilter{})
	for _, tr := range turns {
		if tr.MessageID == r4 && tr.Outcome != model.OutcomeAbandoned {
			t.Errorf("r4 %+v", tr)
		}
	}

	// A restarted exporter resumes from the checkpoint, not the start.
	y, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if n, err := y.Step(ctx); err != nil || n != 0 || y.Position().Cursor != "c1.3.6.55" {
		t.Errorf("restart: %d %v %+v", n, err, y.Position())
	}
	assertNoContent(t, st.DB())
}

// An unknown schema anywhere in a read commits nothing from that read, and
// Run stops on it instead of guessing.
func TestExporterUnknownSchemaCommitsNothing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	bad := append(fixture(t, "facts-export-1.jsonl"), []byte(`{"schema":"ligus.facts.v2","seq":1,"timeUnixMs":1,"kind":"reply","attributes":{}}`+"\n")...)
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	now := ms(12, 0)
	x, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if _, err := x.Step(ctx); !errors.Is(err, ligus.ErrUnknownSchema) {
		t.Fatalf("step: %v", err)
	}
	if turns, _ := st.LigusTurns(ctx, store.LigusFilter{}); len(turns) != 0 {
		t.Errorf("committed %d turns from a failed read", len(turns))
	}
	if x.Position() != (ligus.Position{}) {
		t.Errorf("position moved: %+v", x.Position())
	}
	if err := x.Run(ctx, time.Millisecond); !errors.Is(err, ligus.ErrUnknownSchema) {
		t.Errorf("run: %v", err)
	}
}

// The default source runs the Ligus CLI's export and passes the cursor
// from the previous export's last line as --since.
func TestCommandSourceRunsFactsExport(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	argsLog := filepath.Join(dir, "args")
	fixtureDir := testfixtures.Path("ligus", "")
	script := "#!/bin/sh\necho \"$@\" >> " + argsLog + "\n" +
		"case \"$5\" in 0) cat " + filepath.Join(fixtureDir, "facts-export-1.jsonl") + ";; *) cat " + filepath.Join(fixtureDir, "facts-export-2.jsonl") + ";; esac\n"
	bin := filepath.Join(dir, "ligus")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	now := ms(12, 0)
	x, _ := newExporter(t, st, &ligus.CommandSource{Bin: bin}, &now)
	for range 2 {
		if _, err := x.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(argsLog)
	if want := "facts export --jsonl --since 0\nfacts export --jsonl --since c1.0.6.40\n"; string(got) != want {
		t.Errorf("invocations:\n%s\nwant:\n%s", got, want)
	}
	if x.Position().Cursor != "c1.3.6.55" {
		t.Errorf("cursor %+v", x.Position())
	}
	// A failing export commits nothing.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho boom >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Step(ctx); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("failed export: %v", err)
	}
	if x.Position().Cursor != "c1.3.6.55" {
		t.Errorf("cursor moved on a failed export: %+v", x.Position())
	}
}

// A directory source reads each export file once, in name order.
func TestDirSource(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	exports := filepath.Join(dir, "exports")
	_ = os.Mkdir(exports, 0o700)
	_ = os.WriteFile(filepath.Join(exports, "0001.jsonl"), fixture(t, "facts-export-1.jsonl"), 0o600)
	now := ms(12, 0)
	x, _ := newExporter(t, st, &ligus.DirSource{Path: exports}, &now)
	if n, err := x.Step(ctx); err != nil || n != 16 {
		t.Fatalf("%d %v", n, err)
	}
	_ = os.WriteFile(filepath.Join(exports, "0002.jsonl"), fixture(t, "facts-export-2.jsonl"), 0o600)
	if n, err := x.Step(ctx); err != nil || n != 17 || x.Position().File != "0002.jsonl" {
		t.Fatalf("%d %v %+v", n, err, x.Position())
	}
	if n, err := x.Step(ctx); err != nil || n != 0 {
		t.Fatalf("re-read: %d %v", n, err)
	}
}

// assertNoContent scans every table for raw Ligus identities and for the
// free text the fixture smuggles into a guard source, a proposal title and
// a reply body.
func assertNoContent(t *testing.T, db *sql.DB) {
	t.Helper()
	scanned := 0
	scanStore(t, db, func(tbl, col, s string) {
		scanned++
		l := strings.ToLower(s)
		for _, bad := range []string{"ca1a0000", "canary-", "secret migration", "private answer", "env file"} {
			if strings.Contains(l, bad) {
				t.Errorf("%q stored in %s.%s: %.200s", bad, tbl, col, s)
			}
		}
	})
	if scanned == 0 {
		t.Error("nothing scanned")
	}
	var state []byte
	if err := db.QueryRow(`SELECT state FROM ligus_checkpoints LIMIT 1`).Scan(&state); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if !bytes.Contains(state, []byte(pid(rawAgentA))) {
		t.Errorf("checkpoint state lacks the agent's pseudonym: %.300s", state)
	}
}

func scanStore(t *testing.T, db *sql.DB, f func(table, col, value string)) {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	for _, tbl := range tables {
		r, err := db.Query(`SELECT * FROM ` + tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := r.Columns()
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				switch x := v.(type) {
				case string:
					f(tbl, cols[i], x)
				case []byte:
					f(tbl, cols[i], string(x))
				}
			}
		}
		r.Close()
	}
}
