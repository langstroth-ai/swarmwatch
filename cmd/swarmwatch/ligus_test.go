package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func writeExports(t *testing.T, dir string) string {
	t.Helper()
	exports := filepath.Join(dir, "exports")
	if err := os.MkdirAll(exports, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"facts-export-1.jsonl", "facts-export-2.jsonl"} {
		b, err := os.ReadFile(testfixtures.Path("ligus", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(exports, []string{"0001.jsonl", "0002.jsonl"}[i]), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return exports
}

// `swarmwatch ligus -once -facts <dir>` reads the mounted exports, and the
// store holds no raw Ligus identity and none of the free text the fixture
// smuggles into an id field, a proposal title or a reply body.
func TestLigusOnce(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := runLigus(context.Background(), []string{"-once", "-facts", writeExports(t, dir), "-data-dir", filepath.Join(dir, "sw")}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "read 33 facts") || !strings.Contains(out.String(), "unknown=1") ||
		!strings.Contains(out.String(), `"workflows.completed_today"`) {
		t.Fatalf("output:\n%s", out.String())
	}
	sw, err := sql.Open("sqlite", filepath.Join(dir, "sw", "swarmwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sw.Close()
	tables, err := sw.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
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
	checked, ligusRows := 0, 0
	for _, tbl := range names {
		rows, err := sw.Query(`SELECT * FROM ` + tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			if strings.HasPrefix(tbl, "ligus_") {
				ligusRows++
			}
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				var s string
				switch x := v.(type) {
				case string:
					s = x
				case []byte:
					s = string(x)
				}
				s = strings.ToLower(s)
				for _, bad := range []string{"ca1a0000", "canary-", "secret migration plan", "private answer", "env file"} {
					if strings.Contains(s, bad) {
						t.Errorf("%q stored in %s.%s", bad, tbl, cols[i])
					}
				}
				if tbl == "ligus_checkpoints" && cols[i] == "state" {
					checked++
				}
			}
		}
		rows.Close()
	}
	if checked == 0 || ligusRows < 10 {
		t.Errorf("scanned %d checkpoint states and %d ligus rows", checked, ligusRows)
	}
}

// The reader never opens a SQLite file: pointed at a Ligus database it
// fails on the first line (it is not a facts export) and leaves the file
// byte for byte as it was, with no tables added.
func TestLigusNeverOpensTheLigusDatabase(t *testing.T) {
	dir := t.TempDir()
	ligusDB := filepath.Join(dir, "ligus.db")
	db, err := sql.Open("sqlite", ligusDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE events (row_id INTEGER PRIMARY KEY, envelope_json TEXT);
		INSERT INTO events (envelope_json) VALUES ('{"payload":{"kind":"messageAppended","message":{"body":"secret"}}}')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	before, err := os.ReadFile(ligusDB)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-once", "-facts", ligusDB, "-data-dir", filepath.Join(dir, "sw")},
		// -db naming the input is refused before anything is opened.
		{"-once", "-facts", ligusDB, "-db", ligusDB, "-data-dir", filepath.Join(dir, "sw")},
	} {
		var out bytes.Buffer
		if err := runLigus(context.Background(), args, &out); err == nil {
			t.Errorf("%v: accepted a SQLite file as facts", args)
		}
	}
	after, err := os.ReadFile(ligusDB)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the Ligus database changed")
	}
	if _, err := os.Stat(ligusDB + "-wal"); err == nil {
		t.Error("the Ligus database was opened (WAL file created)")
	}
}

// -facts - reads one export from stdin.
func TestLigusStdin(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(testfixtures.Path("ligus", "facts-export-1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	old := stdin
	stdin = bytes.NewReader(b)
	defer func() { stdin = old }()
	var out bytes.Buffer
	if err := runLigus(context.Background(), []string{"-facts", "-", "-data-dir", filepath.Join(dir, "sw")}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "read 16 facts") || !strings.Contains(out.String(), `cursor "c1.0.6.40"`) {
		t.Fatalf("output:\n%s", out.String())
	}
}
