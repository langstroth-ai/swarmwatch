package ligus_test

import (
	"context"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ligus"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// swarmwatch reads Ligus only through its facts export: no file of the
// ligus package (tests aside) may import a database driver or database/sql,
// so it cannot open Ligus's database (or any SQLite file) at all.
func TestLigusPackageNeverOpensSQLite(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "database/sql" || strings.Contains(p, "sqlite") || strings.HasSuffix(p, "/store/sqlite") {
				t.Errorf("%s imports %s: the Ligus reader must not open databases", f, p)
			}
		}
		checked++
	}
	if checked < 5 {
		t.Fatalf("checked only %d files", checked)
	}
}

// Rows from before pseudonymous ids (migration 0904) are dropped when the
// migration runs again, and the exporter rebuilds them from the facts.
func TestMigrationDropsPreHashLigusRows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "facts.jsonl")
	if err := os.WriteFile(path, append(fixture(t, "facts-export-1.jsonl"), fixture(t, "facts-export-2.jsonl")...), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "swarmwatch.db")
	st, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := ms(12, 10)
	x, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	const rawCoder, canaryName = "ca1a0000-a9e7-4000-8000-000000000004", "canary-agentname-"
	db := st.DB()
	for _, q := range []string{
		`INSERT INTO ligus_agents (id, workspace_id, name, runtime_id, host_id) VALUES ('` + rawCoder + `', 'w', '` + canaryName + `coder', 'claude-code', '` + rawDevice1 + `')`,
		`INSERT INTO ligus_hosts (id, workspace_id, kind) VALUES ('` + rawDevice1 + `', 'w', 'device')`,
		`INSERT INTO spans (trace_id, span_id, name, kind, runtime, agent_id, agent_name, start_ns, end_ns, attrs)
			VALUES ('t', 's', 'invoke_agent', 'invoke_agent', 'ligus', '` + rawCoder + `', '` + canaryName + `coder', 1, 2, '{"swarmwatch.host.id":"` + rawDevice1 + `"}')`,
		`INSERT INTO runs (id, root_id, runtime, agent_id, agent_name, status, start_ns, end_ns, updated_at_ns)
			VALUES ('run_old', 'run_old', 'ligus', '` + rawCoder + `', '` + canaryName + `coder', 'ok', 1, 2, 2)`,
		`INSERT INTO alerts (id, rule, severity, labels, state, value, threshold, since_ns)
			VALUES ('a_keep', 'endpoint-down', 'warning', '{"endpoint":"llama"}', 'firing', 1, 1, 1)`,
		`INSERT INTO spans (trace_id, span_id, name, kind, runtime, start_ns, end_ns) VALUES ('cc', 'cc', 'x', 'invoke_agent', 'claude-code', 1, 2)`,
		`DELETE FROM schema_migrations WHERE version = 904`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	st.Close()

	st, err = sqlite.Open(ctx, dbPath) // applies 0904 again
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db = st.DB()
	for _, q := range []string{
		`SELECT COUNT(*) FROM ligus_checkpoints`, `SELECT COUNT(*) FROM ligus_agents`, `SELECT COUNT(*) FROM ligus_turns`,
		`SELECT COUNT(*) FROM spans WHERE runtime = 'ligus'`, `SELECT COUNT(*) FROM runs WHERE runtime = 'ligus'`,
		`SELECT COUNT(*) FROM events WHERE runtime = 'ligus'`,
	} {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s = %d (%v), want 0", q, n, err)
		}
	}
	for _, q := range []string{`SELECT COUNT(*) FROM spans WHERE runtime = 'claude-code'`, `SELECT COUNT(*) FROM alerts WHERE id = 'a_keep'`} {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s = %d (%v), want 1", q, n, err)
		}
	}
	// With its checkpoint gone the exporter reads the facts from the start
	// and rebuilds with pseudonyms.
	y, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if n, err := y.Step(ctx); err != nil || n != 33 {
		t.Fatalf("re-read %d facts, %v", n, err)
	}
	agents, _ := st.LigusAgents(ctx, pid(rawWorkspace))
	if len(agents) != 2 {
		t.Errorf("agents after rebuild: %+v", agents)
	}
	assertNoContent(t, db)
}

// The dashboard counts what the facts determine.
func TestDashboardFromFacts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := openStore(t, dir)
	path := filepath.Join(dir, "facts.jsonl")
	if err := os.WriteFile(path, fixture(t, "facts-export-1.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := ms(12, 0)
	x, _ := newExporter(t, st, &ligus.FileSource{Path: path}, &now)
	if _, err := x.Step(ctx); err != nil {
		t.Fatal(err)
	}
	ws := pid(rawWorkspace)
	if got := x.Mapper.Workspaces(); len(got) != 1 || got[0] != ws {
		t.Fatalf("workspaces %v", got)
	}
	d := x.Mapper.Dashboard(ws, ms(12, 1), time.UTC)
	if d.AgentsTotal != 2 || d.AgentsBusy != 2 || d.ProposalsOpen != 1 || d.WorkflowsAwait != 1 || d.TurnsToday != 4 || d.Turns7d != 4 {
		t.Errorf("dashboard %+v", d)
	}
	if d.TurnsByAgent7d[ligus.AgentLabel(pid(rawAgentA))] != 2 || d.TurnsByAgent7d[ligus.PrimaryAgent] != 1 {
		t.Errorf("by agent %+v", d.TurnsByAgent7d)
	}
}
