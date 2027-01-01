// Package sqlite is the SQLite store backend (pure Go, no cgo) for the local
// and hub tiers. Schema: migrations/*.sql, rationale in
// docs/adr/0004-sqlite-schema-v0.md.
package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store is a SQLite-backed store.Store.
type Store struct {
	db   *sql.DB
	path string
}

var _ store.Store = (*Store)(nil)

// Options tune Open.
type Options struct {
	// NoPreMigrationBackup skips the snapshot taken before pending
	// migrations are applied to an existing database.
	NoPreMigrationBackup bool
	// NoIntegrityCheck skips PRAGMA quick_check on open.
	NoIntegrityCheck bool
}

// Open opens (creating if needed) the database at path and migrates it.
// Use ":memory:" for an ephemeral database. On an existing file it first
// runs quick_check (ErrCorrupt), refuses a schema newer than the binary
// (ErrSchemaNewer) and snapshots the database before applying pending
// migrations (docs/adr/0006-resilience.md).
func Open(ctx context.Context, path string) (*Store, error) {
	return OpenWith(ctx, path, Options{})
}

// OpenWith is Open with options.
func OpenWith(ctx context.Context, path string, opt Options) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	if path == ":memory:" {
		dsn = "file::memory:?_txlock=immediate"
	}
	if path != ":memory:" {
		if err := privateFiles(path); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite has a single writer anyway, and an in-memory
	// database exists per connection. Revisit with a read pool when the
	// hub tier needs it (PLAN.md WS1).
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path}
	if path != ":memory:" && !opt.NoIntegrityCheck {
		if err := check(ctx, db, true); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w (restore the newest good backup: swarmwatch restore -from <backups> -force; see docs/adr/0006-resilience.md)", path, err)
		}
	}
	if err := s.migrate(ctx, !opt.NoPreMigrationBackup && path != ":memory:"); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// privateFiles makes the database file owner-only (0600) before SQLite
// opens it: SQLite gives its -wal and -shm files the database file's mode,
// so a new database is created 0600, and an existing one (and its WAL and
// shared memory) loses group and other access. It is best effort for files
// this process does not own.
func privateFiles(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm()&0o077 == 0 {
			continue
		}
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, os.ErrPermission) {
			return err
		}
	}
	return nil
}

// ErrSchemaNewer is returned by Open for a database migrated by a newer
// binary.
var ErrSchemaNewer = errors.New("database schema is newer than this binary")

// keepPreMigrate is how many pre-migration snapshots are kept per database.
const keepPreMigrate = 2

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the handle for tests and ad-hoc tooling.
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) migrate(ctx context.Context, preBackup bool) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at_ns INTEGER NOT NULL)`); err != nil {
		return err
	}
	known, maxKnown, err := knownMigrations()
	if err != nil {
		return err
	}
	applied, err := schemaVersions(ctx, s.db)
	if err != nil {
		return err
	}
	have := map[int]bool{}
	var unknown []string
	maxApplied := 0
	for _, v := range applied {
		have[v] = true
		maxApplied = max(maxApplied, v)
		if _, ok := known[v]; !ok {
			unknown = append(unknown, strconv.Itoa(v))
		}
	}
	if len(unknown) > 0 {
		hint := ""
		if baks, _ := filepath.Glob(s.path + ".pre-migrate-*"); len(baks) > 0 {
			sort.Strings(baks)
			hint = "; to roll back, restore the pre-migration copy " + baks[len(baks)-1]
		}
		return fmt.Errorf("%w: it has migration(s) %s that this binary (up to %d) does not know: run a newer swarmwatch%s",
			ErrSchemaNewer, strings.Join(unknown, ", "), maxKnown, hint)
	}
	var pending []int
	for v := range known {
		if !have[v] {
			pending = append(pending, v)
		}
	}
	sort.Ints(pending)
	if len(pending) > 0 && len(applied) > 0 && preBackup {
		dst := fmt.Sprintf("%s.pre-migrate-%04d-to-%04d-%s.db", s.path, maxApplied, maxKnown, time.Now().UTC().Format("20060102T150405Z"))
		if err := Snapshot(ctx, s.path, dst); err != nil {
			return fmt.Errorf("pre-migration backup (not migrating without one): %w", err)
		}
		_ = os.Chmod(dst, 0o600)
		prunePreMigrate(s.path)
	}
	for _, v := range pending {
		name := known[v]
		body, err := migrations.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations VALUES (?, ?)`, v, time.Now().UnixNano()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// knownMigrations returns the embedded migrations by version, and the
// highest version.
func knownMigrations() (map[int]string, int, error) {
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return nil, 0, err
	}
	known := map[int]string{}
	maxKnown := 0
	for _, name := range names {
		base := strings.TrimPrefix(name, "migrations/")
		v, err := strconv.Atoi(strings.SplitN(base, "_", 2)[0])
		if err != nil {
			return nil, 0, fmt.Errorf("migration %s: bad version prefix", name)
		}
		known[v] = name
		maxKnown = max(maxKnown, v)
	}
	return known, maxKnown, nil
}

// prunePreMigrate keeps the newest keepPreMigrate snapshots of path.
func prunePreMigrate(path string) {
	baks, _ := filepath.Glob(path + ".pre-migrate-*")
	sort.Slice(baks, func(i, j int) bool { return mtime(baks[i]).After(mtime(baks[j])) })
	for _, b := range baks[min(keepPreMigrate, len(baks)):] {
		_ = os.Remove(b)
	}
}

func mtime(p string) time.Time {
	fi, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// Path returns the database file path (":memory:" for an ephemeral one).
func (s *Store) Path() string { return s.path }

func ns(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNS(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

func jsonMap(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// EventID is the content hash that makes event writes idempotent.
func EventID(e model.Event) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%d|%s|%s|%s|%s|", e.Runtime, e.Name, e.Time.UnixNano(), e.TraceID, e.SpanID, e.SessionID, e.AgentID)
	h.Write([]byte(jsonMap(e.Attributes))) // json.Marshal sorts map keys
	return "ev_" + hex.EncodeToString(h.Sum(nil)[:12])
}

// WriteBatch implements store.Store.
func (s *Store) WriteBatch(ctx context.Context, b model.Batch) ([]store.SessionRef, error) {
	if b.Empty() {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	seen := map[store.SessionRef]bool{}
	var refs []store.SessionRef
	touch := func(rt, sess string) {
		r := store.SessionRef{Runtime: rt, SessionID: sess}
		if !seen[r] {
			seen[r] = true
			refs = append(refs, r)
		}
	}
	if len(b.Spans) > 0 {
		st, err := tx.PrepareContext(ctx, `INSERT INTO spans
			(trace_id, span_id, parent_span_id, name, kind, runtime, session_id, agent_id, parent_agent_id, agent_name, model, tool_name,
			 start_ns, end_ns, status_error, outcome, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
			 cost_usd, usage_reported, attrs)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (trace_id, span_id) DO NOTHING`)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		for _, sp := range b.Spans {
			u := sp.Usage
			if _, err := st.ExecContext(ctx, sp.TraceID, sp.SpanID, sp.ParentSpanID, sp.Name, string(sp.Kind), sp.Runtime, sp.SessionID,
				sp.AgentID, sp.ParentAgent, sp.AgentName, sp.Model, sp.ToolName, ns(sp.Start), ns(sp.End), b2i(sp.StatusError), string(sp.Outcome),
				u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens, u.CostUSD, b2i(u.Reported),
				jsonMap(sp.Attributes)); err != nil {
				return nil, fmt.Errorf("insert span: %w", err)
			}
			touch(sp.Runtime, sp.SessionID)
		}
	}
	if len(b.Events) > 0 {
		st, err := tx.PrepareContext(ctx, `INSERT INTO events
			(id, name, runtime, time_ns, trace_id, span_id, session_id, agent_id, parent_agent_id, model,
			 input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, usage_reported, attrs, outcome)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		for _, e := range b.Events {
			u := e.Usage
			if _, err := st.ExecContext(ctx, EventID(e), e.Name, e.Runtime, ns(e.Time), e.TraceID, e.SpanID, e.SessionID, e.AgentID,
				e.ParentAgent, e.Model, u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens,
				u.CostUSD, b2i(u.Reported), jsonMap(e.Attributes), string(e.Outcome)); err != nil {
				return nil, fmt.Errorf("insert event: %w", err)
			}
			if e.SessionID != "" {
				touch(e.Runtime, e.SessionID)
			}
		}
	}
	if len(b.Metrics) > 0 {
		st, err := tx.PrepareContext(ctx, `INSERT INTO metric_points (name, runtime, time_ns, value, temporality, labels) VALUES (?,?,?,?,?,?)`)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		for _, m := range b.Metrics {
			if _, err := st.ExecContext(ctx, m.Name, m.Runtime, ns(m.Time), m.Value, m.Temporality, jsonMap(m.Labels)); err != nil {
				return nil, fmt.Errorf("insert metric: %w", err)
			}
		}
	}
	if len(refs) > 0 {
		now := time.Now().UnixNano()
		for _, r := range refs {
			if r.SessionID == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, markPendingSQL, r.Runtime, r.SessionID, now); err != nil {
				return nil, fmt.Errorf("mark pending: %w", err)
			}
		}
	}
	return refs, tx.Commit()
}

const spanCols = `trace_id, span_id, parent_span_id, name, kind, runtime, session_id, agent_id, parent_agent_id, agent_name, model, tool_name,
	start_ns, end_ns, status_error, outcome, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
	cost_usd, usage_reported, attrs`

func scanSpans(rows *sql.Rows) ([]model.Span, error) {
	defer rows.Close()
	var out []model.Span
	for rows.Next() {
		var sp model.Span
		var kind, outcome, attrs string
		var start, end int64
		var serr, rep int
		u := &sp.Usage
		if err := rows.Scan(&sp.TraceID, &sp.SpanID, &sp.ParentSpanID, &sp.Name, &kind, &sp.Runtime, &sp.SessionID, &sp.AgentID,
			&sp.ParentAgent, &sp.AgentName, &sp.Model, &sp.ToolName, &start, &end, &serr, &outcome, &u.InputTokens, &u.OutputTokens,
			&u.CacheReadTokens, &u.CacheWriteTokens, &u.ReasoningTokens, &u.CostUSD, &rep, &attrs); err != nil {
			return nil, err
		}
		sp.Kind, sp.Outcome = model.Kind(kind), model.Outcome(outcome)
		sp.Start, sp.End = fromNS(start), fromNS(end)
		sp.StatusError, u.Reported = serr == 1, rep == 1
		_ = json.Unmarshal([]byte(attrs), &sp.Attributes)
		out = append(out, sp)
	}
	return out, rows.Err()
}

// SessionRecords implements store.Store.
func (s *Store) SessionRecords(ctx context.Context, ref store.SessionRef) ([]model.Span, []model.Event, []string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+spanCols+` FROM spans WHERE runtime = ? AND session_id = ?`, ref.Runtime, ref.SessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	spans, err := scanSpans(rows)
	if err != nil {
		return nil, nil, nil, err
	}
	erows, err := s.db.QueryContext(ctx, `SELECT id, name, runtime, time_ns, trace_id, span_id, session_id, agent_id, parent_agent_id, model,
		input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, usage_reported, attrs, outcome
		FROM events WHERE runtime = ? AND session_id = ?`, ref.Runtime, ref.SessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	defer erows.Close()
	var events []model.Event
	var ids []string
	for erows.Next() {
		var e model.Event
		var id, attrs, outcome string
		var t int64
		var rep int
		u := &e.Usage
		if err := erows.Scan(&id, &e.Name, &e.Runtime, &t, &e.TraceID, &e.SpanID, &e.SessionID, &e.AgentID, &e.ParentAgent, &e.Model,
			&u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.ReasoningTokens, &u.CostUSD, &rep, &attrs, &outcome); err != nil {
			return nil, nil, nil, err
		}
		e.Time, u.Reported, e.Outcome = fromNS(t), rep == 1, model.Outcome(outcome)
		_ = json.Unmarshal([]byte(attrs), &e.Attributes)
		events = append(events, e)
		ids = append(ids, id)
	}
	return spans, events, ids, erows.Err()
}

// ReplaceGraph implements store.Store.
func (s *Store) ReplaceGraph(ctx context.Context, ref store.SessionRef, g store.Graph) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE runtime = ? AND session_id = ?`, ref.Runtime, ref.SessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM edges WHERE runtime = ? AND session_id = ?`, ref.Runtime, ref.SessionID); err != nil {
		return err
	}
	now := time.Now().UnixNano()
	for _, r := range g.Runs {
		models, _ := json.Marshal(r.Models)
		if r.Models == nil {
			models = []byte("[]")
		}
		u := r.Usage
		if _, err := tx.ExecContext(ctx, `INSERT INTO runs (id, root_id, parent_id, runtime, session_id, agent_id, agent_name, status,
			start_ns, end_ns, turns, tool_calls, models, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
			reasoning_tokens, cost_usd, updated_at_ns, host, host_source) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET root_id=excluded.root_id, parent_id=excluded.parent_id, status=excluded.status,
			start_ns=excluded.start_ns, end_ns=excluded.end_ns, turns=excluded.turns, tool_calls=excluded.tool_calls,
			models=excluded.models, input_tokens=excluded.input_tokens, output_tokens=excluded.output_tokens,
			cache_read_tokens=excluded.cache_read_tokens, cache_write_tokens=excluded.cache_write_tokens,
			reasoning_tokens=excluded.reasoning_tokens, cost_usd=excluded.cost_usd, updated_at_ns=excluded.updated_at_ns,
			host=excluded.host, host_source=excluded.host_source`,
			r.ID, r.RootID, r.ParentID, r.Runtime, r.SessionID, r.AgentID, r.AgentName, string(r.Status), ns(r.Start), ns(r.End),
			r.Turns, r.ToolCalls, string(models), u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens,
			u.ReasoningTokens, u.CostUSD, now, r.Host, r.HostSource); err != nil {
			return fmt.Errorf("insert run: %w", err)
		}
	}
	for _, e := range g.Edges {
		if _, err := tx.ExecContext(ctx, `INSERT INTO edges (from_run, to_run, kind, evidence, confidence, reason, runtime, session_id)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT (from_run, to_run, kind) DO UPDATE SET evidence=excluded.evidence,
			confidence=excluded.confidence, reason=excluded.reason`,
			e.From, e.To, string(e.Kind), string(e.Evidence), e.Confidence, e.Reason, ref.Runtime, ref.SessionID); err != nil {
			return fmt.Errorf("insert edge: %w", err)
		}
	}
	if len(g.SpanRun) > 0 {
		st, err := tx.PrepareContext(ctx, `UPDATE spans SET run_id = ? WHERE trace_id = ? AND span_id = ?`)
		if err != nil {
			return err
		}
		defer st.Close()
		for k, run := range g.SpanRun {
			tid, sid, _ := strings.Cut(k, "/")
			if _, err := st.ExecContext(ctx, run, tid, sid); err != nil {
				return err
			}
		}
	}
	if len(g.EventRun) > 0 {
		st, err := tx.PrepareContext(ctx, `UPDATE events SET run_id = ? WHERE id = ?`)
		if err != nil {
			return err
		}
		defer st.Close()
		for id, run := range g.EventRun {
			if _, err := st.ExecContext(ctx, run, id); err != nil {
				return err
			}
		}
	}
	if err := replaceGraphExtras(ctx, tx, ref, g); err != nil {
		return err
	}
	return tx.Commit()
}

const runCols = `id, root_id, parent_id, runtime, session_id, agent_id, agent_name, status, start_ns, end_ns, turns, tool_calls, models,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, updated_at_ns, host, host_source`

type scanner interface{ Scan(...any) error }

func scanRun(sc scanner, extra ...any) (model.Run, error) {
	var r model.Run
	var status, models string
	var start, end, upd int64
	u := &r.Usage
	dest := []any{&r.ID, &r.RootID, &r.ParentID, &r.Runtime, &r.SessionID, &r.AgentID, &r.AgentName, &status, &start, &end,
		&r.Turns, &r.ToolCalls, &models, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens,
		&u.ReasoningTokens, &u.CostUSD, &upd, &r.Host, &r.HostSource}
	if err := sc.Scan(append(dest, extra...)...); err != nil {
		return r, err
	}
	r.Status = model.RunStatus(status)
	r.Start, r.End, r.UpdatedAt = fromNS(start), fromNS(end), fromNS(upd)
	_ = json.Unmarshal([]byte(models), &r.Models)
	u.Reported = u.Total() > 0
	return r, nil
}

// ListRuns implements store.Store. Roll-ups cover each run's whole tree when
// the run is a root.
func (s *Store) ListRuns(ctx context.Context, f store.RunFilter) ([]store.RunSummary, error) {
	q := `SELECT ` + prefixed("r", runCols) + `,
		(SELECT COUNT(*) - 1 FROM runs d WHERE d.root_id = r.id),
		(SELECT COALESCE(SUM(input_tokens),0) FROM runs d WHERE d.root_id = r.id),
		(SELECT COALESCE(SUM(output_tokens),0) FROM runs d WHERE d.root_id = r.id),
		(SELECT COALESCE(SUM(cache_read_tokens),0) FROM runs d WHERE d.root_id = r.id),
		(SELECT COALESCE(SUM(cache_write_tokens),0) FROM runs d WHERE d.root_id = r.id),
		(SELECT COALESCE(SUM(reasoning_tokens),0) FROM runs d WHERE d.root_id = r.id),
		(SELECT COALESCE(SUM(cost_usd),0) FROM runs d WHERE d.root_id = r.id)
		FROM runs r WHERE 1=1`
	var args []any
	if f.RootsOnly {
		q += ` AND r.parent_id = ''`
	}
	if f.Runtime != "" {
		q += ` AND r.runtime = ?`
		args = append(args, f.Runtime)
	}
	if f.Host != "" {
		names := hostNames(f.Host, f.HostNames)
		if f.RootsOnly {
			q += ` AND r.id IN (SELECT h.root_id FROM runs h WHERE h.host IN (` + placeholders(len(names)) + `))`
		} else {
			q += ` AND r.host IN (` + placeholders(len(names)) + `)`
		}
		for _, n := range names {
			args = append(args, n)
		}
	}
	if f.HideTests {
		q += ` AND r.runtime NOT IN (?` + strings.Repeat(",?", len(store.TestRuntimes)-1) + `)`
		for _, rt := range store.TestRuntimes {
			args = append(args, rt)
		}
	}
	if !f.Since.IsZero() {
		q += ` AND r.end_ns >= ?`
		args = append(args, f.Since.UnixNano())
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q += ` ORDER BY r.start_ns DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.RunSummary{}
	for rows.Next() {
		var rs store.RunSummary
		tu := &rs.TreeUsage
		r, err := scanRun(rows, &rs.Descendants, &tu.InputTokens, &tu.OutputTokens, &tu.CacheReadTokens, &tu.CacheWriteTokens, &tu.ReasoningTokens, &tu.CostUSD)
		if err != nil {
			return nil, err
		}
		if rs.Descendants < 0 {
			rs.Descendants = 0
		}
		tu.Reported = tu.Total() > 0
		rs.Run = r
		rs.Test = store.IsTestRuntime(r.Runtime)
		out = append(out, rs)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if f.RootsOnly && len(out) > 0 {
		if err := s.treeFingerprints(ctx, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// treeFingerprints fills Health and Subagents of root summaries with one
// query over the listed trees.
func (s *Store) treeFingerprints(ctx context.Context, roots []store.RunSummary) error {
	idx := make(map[string]int, len(roots))
	args := make([]any, 0, len(roots))
	for i := range roots {
		idx[roots[i].ID] = i
		args = append(args, roots[i].ID)
		roots[i].Health = &store.TreeHealth{Counts: map[model.RunStatus]int{}, Cells: []model.RunStatus{}}
	}
	q := `SELECT root_id, id, agent_name, agent_id, status, host FROM runs WHERE root_id IN (?` +
		strings.Repeat(",?", len(args)-1) + `) ORDER BY root_id, (id = root_id) DESC, start_ns, id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	names := make([]map[string]int, len(roots))
	for rows.Next() {
		var root, id, name, agentID, status, host string
		if err := rows.Scan(&root, &id, &name, &agentID, &status, &host); err != nil {
			return err
		}
		i, ok := idx[root]
		if !ok {
			continue
		}
		if host != "" && !slices.Contains(roots[i].Hosts, host) {
			roots[i].Hosts = append(roots[i].Hosts, host) // rows come root first
		}
		h := roots[i].Health
		st := model.RunStatus(status)
		h.Counts[st]++
		if len(h.Cells) < store.MaxHealthCells {
			h.Cells = append(h.Cells, st)
		}
		if id == root {
			continue
		}
		if name == "" {
			name = agentID
		}
		if name == "" {
			name = "unnamed"
		}
		if names[i] == nil {
			names[i] = map[string]int{}
		}
		names[i][name]++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, m := range names {
		for n, c := range m {
			roots[i].Subagents = append(roots[i].Subagents, store.SubagentCount{Name: n, Count: c})
		}
		sort.Slice(roots[i].Subagents, func(a, b int) bool {
			x, y := roots[i].Subagents[a], roots[i].Subagents[b]
			if x.Count != y.Count {
				return x.Count > y.Count
			}
			return x.Name < y.Name
		})
	}
	return nil
}

func prefixed(alias, cols string) string {
	parts := strings.Split(cols, ",")
	for i, p := range parts {
		parts[i] = alias + "." + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}

// GetRun implements store.Store.
func (s *Store) GetRun(ctx context.Context, id string) (model.Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, store.ErrNotFound
	}
	return r, err
}

// Tree implements store.Store.
func (s *Store) Tree(ctx context.Context, id string) (store.Tree, error) {
	r, err := s.GetRun(ctx, id)
	if err != nil {
		return store.Tree{}, err
	}
	t := store.Tree{RootID: r.RootID, Runs: []model.Run{}, Edges: []model.Edge{}}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runCols+` FROM runs WHERE root_id = ? ORDER BY start_ns, id`, r.RootID)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return t, err
		}
		ids[run.ID] = true
		t.Runs = append(t.Runs, run)
	}
	if err := rows.Err(); err != nil {
		return t, err
	}
	erows, err := s.db.QueryContext(ctx, `SELECT e.from_run, e.to_run, e.kind, e.evidence, e.confidence, e.reason,
		e.ready_ns, e.claimed_ns
		FROM edges e JOIN runs r ON r.id = e.to_run WHERE r.root_id = ? ORDER BY e.from_run, e.to_run, e.kind`, r.RootID)
	if err != nil {
		return t, err
	}
	defer erows.Close()
	for erows.Next() {
		var e model.Edge
		var kind, ev string
		var ready, claimed int64
		if err := erows.Scan(&e.From, &e.To, &kind, &ev, &e.Confidence, &e.Reason, &ready, &claimed); err != nil {
			return t, err
		}
		e.Kind, e.Evidence = model.EdgeKind(kind), model.Evidence(ev)
		e.ReadyAt, e.ClaimedAt = fromNS(ready), fromNS(claimed)
		if ready != 0 && claimed != 0 {
			e.WaitMS = max(claimed-ready, 0) / int64(time.Millisecond)
		}
		t.Edges = append(t.Edges, e)
	}
	return t, erows.Err()
}

// RunSpans implements store.Store.
func (s *Store) RunSpans(ctx context.Context, runID string) ([]model.Span, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+spanCols+` FROM spans WHERE run_id = ? ORDER BY start_ns`, runID)
	if err != nil {
		return nil, err
	}
	return scanSpans(rows)
}

// AppendCost implements store.Store.
func (s *Store) AppendCost(ctx context.Context, recs []model.CostRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	for _, c := range recs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO cost_records (id, subject_kind, subject_id, billing_model, quantity, unit, rate,
			amount_usd, confidence, source, start_ns, end_ns, corrects, created_at_ns, billing_account_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			c.ID, c.SubjectKind, c.SubjectID, string(c.BillingModel), c.Quantity, c.Unit, c.Rate, c.AmountUSD, c.Confidence,
			c.Source, ns(c.Start), ns(c.End), c.Corrects, now, c.BillingAccountID); err != nil {
			return fmt.Errorf("append cost %s: %w", c.ID, err)
		}
	}
	return tx.Commit()
}

// Ledger implements store.Store.
func (s *Store) Ledger(ctx context.Context, subjectKind, subjectID string) ([]model.CostRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, subject_kind, subject_id, billing_model, quantity, unit, rate, amount_usd,
		confidence, source, start_ns, end_ns, corrects, billing_account_id FROM cost_records WHERE subject_kind = ? AND subject_id = ? ORDER BY start_ns, id`,
		subjectKind, subjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.CostRecord
	for rows.Next() {
		var c model.CostRecord
		var bm string
		var start, end int64
		if err := rows.Scan(&c.ID, &c.SubjectKind, &c.SubjectID, &bm, &c.Quantity, &c.Unit, &c.Rate, &c.AmountUSD, &c.Confidence,
			&c.Source, &start, &end, &c.Corrects, &c.BillingAccountID); err != nil {
			return nil, err
		}
		c.BillingModel, c.Start, c.End = model.BillingModel(bm), fromNS(start), fromNS(end)
		out = append(out, c)
	}
	return out, rows.Err()
}

// hostNames is a host filter's names: host first, then its other names,
// each once.
func hostNames(host string, others []string) []string {
	out := []string{host}
	for _, n := range others {
		if n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
