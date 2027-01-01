package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// ErrSchemaMismatch is returned by CheckRestorable for a database whose
// schema is not one this binary's migrations produce.
var ErrSchemaMismatch = errors.New("database schema does not match any this binary writes")

// openUntrusted opens a database file that did not come from this process
// (a backup about to be restored): read-only, immutable (no journal, WAL or
// lock files are read or created), with the schema untrusted (its views,
// triggers and defaults may not call functions with side effects) and
// page-level sanity checks on, per SQLite's guidance for untrusted files.
func openUntrusted(path string) (*sql.DB, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1"+
		"&_pragma=trusted_schema(0)&_pragma=cell_size_check(1)&_pragma=mmap_size(0)&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// CheckRestorable vets a database file before it is installed (restore):
// opened read-only as untrusted, PRAGMA integrity_check must return exactly
// "ok", every recorded migration must be one this binary knows
// (ErrSchemaNewer otherwise), and its tables, columns, indexes, views and
// triggers must be exactly what those migrations create (ErrSchemaMismatch:
// a foreign database, or one altered by hand). Run it on a private copy:
// the checked bytes are then the installed bytes.
func CheckRestorable(ctx context.Context, path string) error {
	db, err := openUntrusted(path)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := integrityOK(ctx, db); err != nil {
		return err
	}
	applied, err := schemaVersions(ctx, db)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSchemaMismatch, err)
	}
	if len(applied) == 0 {
		return fmt.Errorf("%w: no schema_migrations (not a swarmwatch database)", ErrSchemaMismatch)
	}
	known, maxKnown, err := knownMigrations()
	if err != nil {
		return err
	}
	var unknown []string
	for _, v := range applied {
		if _, ok := known[v]; !ok {
			unknown = append(unknown, strconv.Itoa(v))
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%w: it has migration(s) %s that this binary (up to %d) does not know: restore with a newer swarmwatch",
			ErrSchemaNewer, strings.Join(unknown, ", "), maxKnown)
	}
	want, err := referenceSchema(ctx, known, applied)
	if err != nil {
		return err
	}
	got, err := schemaShape(ctx, db)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSchemaMismatch, err)
	}
	if diff := diffShape(want, got); diff != "" {
		return fmt.Errorf("%w: %s", ErrSchemaMismatch, diff)
	}
	return nil
}

// integrityOK runs the full integrity check, which must return exactly one
// row, "ok".
func integrityOK(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	if len(msgs) == 1 && msgs[0] == "ok" {
		return nil
	}
	if len(msgs) > 5 {
		msgs = append(msgs[:5], fmt.Sprintf("(%d more)", len(msgs)-5))
	}
	return fmt.Errorf("%w: %s", ErrCorrupt, strings.Join(msgs, "; "))
}

// referenceSchema applies the given migrations, in order, to an empty
// in-memory database and returns its shape.
func referenceSchema(ctx context.Context, known map[int]string, versions []int) (map[string]string, error) {
	ref, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		return nil, err
	}
	defer ref.Close()
	ref.SetMaxOpenConns(1)
	if _, err := ref.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ns INTEGER NOT NULL)`); err != nil {
		return nil, err
	}
	vs := append([]int(nil), versions...)
	sort.Ints(vs)
	for _, v := range vs {
		body, err := migrations.ReadFile(known[v])
		if err != nil {
			return nil, err
		}
		if _, err := ref.ExecContext(ctx, string(body)); err != nil {
			return nil, fmt.Errorf("reference schema: migration %s: %w", known[v], err)
		}
	}
	return schemaShape(ctx, ref)
}

// sqliteInternal reports SQLite's own objects: its sequence and statistics
// tables and the indexes behind PRIMARY KEY and UNIQUE constraints. Any
// other object named sqlite_* (only a hand-edited file has one) is compared
// like the rest, so it fails the check.
func sqliteInternal(o schemaObj) bool {
	switch {
	case o.typ == "table" && (o.name == "sqlite_sequence" || o.name == "sqlite_stat1" || o.name == "sqlite_stat4"):
		return true
	case o.typ == "index" && strings.HasPrefix(o.name, "sqlite_autoindex_") && o.sql == "":
		return true
	}
	return false
}

// normSQL is a CREATE statement without comments and with whitespace runs
// collapsed, so the comparison ignores layout and comments only: a CHECK
// constraint, COLLATE clause, generated column or any other change to the
// statement is a difference.
func normSQL(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'' || c == '"' || c == '`' || c == '[':
			end := c
			if c == '[' {
				end = ']'
			}
			j := i + 1
			for j < len(s) && s[j] != end {
				j++
			}
			b.WriteString(s[i:min(j+1, len(s))])
			i = j
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			for i < len(s) && s[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			j := strings.Index(s[i+2:], "*/")
			if j < 0 {
				i = len(s)
			} else {
				i += j + 3
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// schemaShape describes every schema object but SQLite's own: tables by
// their columns (pragma_table_xinfo: name, type, not null, default, key
// position, hidden/generated) and their CREATE statement, indexes by their
// table, columns and CREATE statement, views and triggers by their SQL.
// The column list alone misses constraints and collations that change what
// the restored server may write or read.
func schemaShape(ctx context.Context, db *sql.DB) (map[string]string, error) {
	objs, err := schemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(objs))
	for _, o := range objs {
		k := o.typ + " " + o.name
		switch o.typ {
		case "table":
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(o.sql)), "CREATE VIRTUAL") {
				out[k] = "virtual " + o.sql
				continue
			}
			cols, err := describe(ctx, db, `SELECT name, type, "notnull", coalesce(dflt_value, ''), pk, hidden FROM pragma_table_xinfo(?) ORDER BY cid`, o.name)
			if err != nil {
				return nil, fmt.Errorf("table %s: %w", o.name, err)
			}
			out[k] = cols + " | " + normSQL(o.sql)
		case "index":
			cols, err := describe(ctx, db, `SELECT coalesce(name, '<expr>'), "desc", coalesce(coll, ''), key FROM pragma_index_xinfo(?) ORDER BY seqno`, o.name)
			if err != nil {
				return nil, fmt.Errorf("index %s: %w", o.name, err)
			}
			out[k] = "on " + o.tbl + ": " + cols + " | " + normSQL(o.sql)
		default: // view, trigger
			out[k] = "on " + o.tbl + ": " + o.sql
		}
	}
	return out, nil
}

type schemaObj struct{ typ, name, tbl, sql string }

func schemaObjects(ctx context.Context, db *sql.DB) ([]schemaObj, error) {
	rows, err := db.QueryContext(ctx, `SELECT type, name, tbl_name, coalesce(sql, '') FROM sqlite_master
		ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var objs []schemaObj
	for rows.Next() {
		var o schemaObj
		if err := rows.Scan(&o.typ, &o.name, &o.tbl, &o.sql); err != nil {
			return nil, err
		}
		if !sqliteInternal(o) {
			objs = append(objs, o)
		}
	}
	return objs, rows.Err()
}

func describe(ctx context.Context, db *sql.DB, q, name string) (string, error) {
	rows, err := db.QueryContext(ctx, q, name)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	var parts []string
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return "", err
		}
		f := make([]string, len(vals))
		for i, v := range vals {
			f[i] = v.String
		}
		parts = append(parts, strings.Join(f, " "))
	}
	return strings.Join(parts, ", "), rows.Err()
}

// diffShape names the first few differences between two shapes, "" when
// they are equal.
func diffShape(want, got map[string]string) string {
	var d []string
	for _, k := range shapeKeys(want) {
		g, ok := got[k]
		switch {
		case !ok:
			d = append(d, "missing "+k)
		case g != want[k]:
			d = append(d, k+" differs")
		}
	}
	for _, k := range shapeKeys(got) {
		if _, ok := want[k]; !ok {
			d = append(d, "unexpected "+k)
		}
	}
	if len(d) > 5 {
		d = append(d[:5], fmt.Sprintf("(%d more)", len(d)-5))
	}
	return strings.Join(d, "; ")
}

func shapeKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
