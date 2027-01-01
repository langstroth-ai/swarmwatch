package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

type replayOpts struct {
	db, dataDir, costConfig string
	fixture, shiftToNow     bool
}

func (o *replayOpts) flags() *flag.FlagSet {
	fs := newFlagSet("replay")
	fs.StringVar(&o.db, "db", "swarmwatch.db", "SQLite database to replay into (relative to the current directory; replay prints the absolute path)")
	fs.BoolVar(&o.shiftToNow, "shift-to-now", false, "move every timestamp so the newest record lands at the present (keeps the spacing): recorded fixtures then show up in the last-24-hours and last-7-days views")
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir(), "directory holding the per-install salt (env SWARMWATCH_DATA_DIR)")
	fs.BoolVar(&o.fixture, "fixture", false, "hash with an empty salt so hashes are reproducible (only for building fixtures and goldens)")
	fs.StringVar(&o.costConfig, "cost-config", "", "cost engine config (JSON) used to write the ledger")
	return fs
}

func runReplay(ctx context.Context, args []string, stdout io.Writer) error {
	var o replayOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return usagef("replay", "no fixture files")
	}
	dbPath, dataDir, fixture, costConfig := &o.db, &o.dataDir, &o.fixture, &o.costConfig
	policy, err := replayPolicy(*dataDir, *fixture)
	if err != nil {
		return err
	}
	var shift time.Duration
	if o.shiftToNow {
		newest, err := ingest.LatestTime(ctx, fs.Args()...)
		if err != nil {
			return err
		}
		if !newest.IsZero() {
			shift = time.Since(newest).Truncate(time.Second)
		}
	}
	st, err := sqlite.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	fresh, err := emptyStore(ctx, st)
	if err != nil {
		return err
	}
	eng, err := setupCost(ctx, st, *costConfig, policy, nil)
	if err != nil {
		return err
	}
	p := pipeline.New(ledger.Hook(st, eng.Writer), policy, nil)
	p.Calibration = st // the ledger hook hides it from New
	sink := ingest.Sink(p)
	if shift != 0 {
		sink = ingest.Shift{Sink: p, By: shift}
	}
	for _, f := range fs.Args() {
		if err := ingest.ReplayFile(ctx, f, sink); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
	}
	if err := eng.Writer.Flush(ctx); err != nil {
		return fmt.Errorf("ledger: %w", err)
	}
	if fresh {
		// A database replay created holds fixture data only: serve keeps
		// it whole rather than pruning it by age (retention).
		if err := st.SetMeta(ctx, sqlite.MetaDataset, sqlite.DatasetFixture); err != nil {
			return err
		}
	}
	roots, err := st.ListRuns(ctx, store.RunFilter{RootsOnly: true, Limit: 20})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%-22s %-12s %-16s %5s %6s %10s\n", "ROOT RUN", "RUNTIME", "AGENT", "KIDS", "TURNS", "COST(USD)")
	for _, r := range roots {
		fmt.Fprintf(stdout, "%-22s %-12s %-16s %5d %6d %10.5f\n", r.ID, r.Runtime, r.AgentName, r.Descendants, r.Turns, r.TreeUsage.CostUSD)
	}
	fmt.Fprintln(stdout)
	writeReplayFiles(stdout, *dbPath, *dataDir, *fixture, shift)
	return nil
}

// writeReplayFiles says where each file went and how to look at it: the
// database (relative to the current directory) and the salt (in the data
// directory) are in different places, which surprised people.
func writeReplayFiles(w io.Writer, dbPath, dataDir string, fixture bool, shift time.Duration) {
	abs := func(p string) string {
		if a, err := filepath.Abs(p); err == nil {
			return a
		}
		return p
	}
	fmt.Fprintf(w, "database  %s\n", abs(dbPath))
	switch {
	case fixture:
		fmt.Fprintln(w, "salt      none (-fixture: empty salt, reproducible hashes)")
	case os.Getenv("SWARMWATCH_SALT_FILE") != "":
		fmt.Fprintf(w, "salt      %s (SWARMWATCH_SALT_FILE)\n", abs(os.Getenv("SWARMWATCH_SALT_FILE")))
	default:
		fmt.Fprintf(w, "salt      %s\n", abs(filepath.Join(dataDir, "salt")))
	}
	if shift != 0 {
		fmt.Fprintf(w, "shifted   %s (newest record now)\n", shift.Round(time.Minute))
	}
	serve := "swarmwatch serve"
	if !fixture && abs(dataDir) != abs(defaultDataDir()) {
		serve += " -data-dir " + shellQuote(abs(dataDir)) // the salt the hashes were made with
	}
	fmt.Fprintf(w, "Next: %s -db %s --open\n", serve, shellQuote(abs(dbPath)))
}

// emptyStore reports whether a store holds no runs and no records yet.
func emptyStore(ctx context.Context, st *sqlite.Store) (bool, error) {
	runs, err := st.ListRuns(ctx, store.RunFilter{Limit: 1})
	if err != nil {
		return false, err
	}
	if len(runs) > 0 {
		return false, nil
	}
	var n int
	if err := st.DB().QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM spans) + (SELECT COUNT(*) FROM events) + (SELECT COUNT(*) FROM metric_points)`).Scan(&n); err != nil {
		return false, err
	}
	return n == 0, nil
}

// replayPolicy returns the redaction policy for a replay. Replays hash with
// the per-install salt, like serve, so a replayed database can be merged
// with or compared to a live one and its hashes can't be recomputed by
// anyone without the salt (docs/adr/0005, "Empty key"). Only fixture
// building uses the empty salt, whose hashes anyone can reproduce.
func replayPolicy(dataDir string, fixture bool) (redact.Policy, error) {
	if fixture {
		return redact.Policy{}, nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return redact.Policy{}, err
	}
	salt, err := resolveSalt(dataDir, os.Getenv("SWARMWATCH_SALT_FILE"))
	if err != nil {
		return redact.Policy{}, fmt.Errorf("salt: %w", err)
	}
	return redact.Policy{Salt: salt}, nil
}
