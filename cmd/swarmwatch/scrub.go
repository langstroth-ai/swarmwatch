package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/datadir"
	"github.com/langstroth-ai/swarmwatch/internal/diskguard"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// scrubberFor adapts a redaction policy to the store's scrub of existing
// rows.
func scrubberFor(p redact.Policy) sqlite.Scrubber {
	return sqlite.Scrubber{Attrs: p.ScrubAttrs, Labels: p.ScrubLabels, AlertLabels: p.ScrubAlertLabels, Name: redact.Field}
}

// scrubExisting cleans rows stored under an older privacy policy (once per
// sqlite.ScrubVersion, or always with force) and logs what it changed.
func scrubExisting(ctx context.Context, st *sqlite.Store, p redact.Policy, force bool, log *slog.Logger) (sqlite.ScrubStats, error) {
	need, err := st.NeedsScrub(ctx)
	if err != nil || (!need && !force) {
		return sqlite.ScrubStats{}, err
	}
	start := time.Now()
	log.Info("privacy scrub: re-applying the attribute allowlist to stored rows (one time)")
	stats, err := st.ScrubExisting(ctx, scrubberFor(p), func(table string, n int64) {
		log.Info("privacy scrub", "table", table, "rows_changed", n)
	})
	if err != nil {
		return stats, fmt.Errorf("privacy scrub: %w", err)
	}
	log.Info("privacy scrub done", "rows_changed", stats.Total(), "took", time.Since(start).Round(time.Millisecond))
	return stats, nil
}

// vacuumAfterScrub rebuilds the database file after a scrub that changed
// rows, so free pages keep none of the old values, when the volume has room
// for it (VACUUM in WAL mode needs about twice the database size).
// Otherwise it says how to do it later.
func vacuumAfterScrub(ctx context.Context, st *sqlite.Store, dbPath string, stats sqlite.ScrubStats, log *slog.Logger) {
	if stats.Total() == 0 || dbPath == ":memory:" {
		return
	}
	const later = "stop serve and run swarmwatch scrub -vacuum; until then free pages of the file may still hold removed values"
	fi, err := os.Stat(dbPath)
	if err != nil {
		log.Warn("privacy scrub: not vacuuming", "err", err, "next", later)
		return
	}
	free, _, err := diskguard.Statfs(filepath.Dir(dbPath))
	if err != nil || free < 2*uint64(fi.Size())+64<<20 {
		log.Warn("privacy scrub: not enough free disk space to VACUUM now", "db_bytes", fi.Size(), "free_bytes", free, "next", later)
		return
	}
	start := time.Now()
	if err := st.Vacuum(ctx); err != nil {
		log.Warn("privacy scrub: VACUUM failed", "err", err, "next", later)
		return
	}
	log.Info("privacy scrub: database file rebuilt (VACUUM)", "took", time.Since(start).Round(time.Millisecond),
		"next", "backups and pre-migration copies taken before this still hold the removed values: take a new backup and delete the older ones")
}

type scrubOpts struct {
	dataDir, db, saltFile, costConfig, alertCfg, colonyConfig, keepLabels string
	vacuum, force                                                         bool
}

func (o *scrubOpts) flags() *flag.FlagSet {
	fs := newFlagSet("scrub")
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir(), "data directory (env SWARMWATCH_DATA_DIR)")
	fs.StringVar(&o.db, "db", "", "database path (default <data-dir>/swarmwatch.db)")
	fs.StringVar(&o.saltFile, "salt-file", os.Getenv("SWARMWATCH_SALT_FILE"), "salt file, when serve uses -salt-file (env SWARMWATCH_SALT_FILE)")
	fs.StringVar(&o.costConfig, "cost-config", os.Getenv("SWARMWATCH_COST_CONFIG"), "serve's -cost-config, so labels its power metrics match on are kept (env SWARMWATCH_COST_CONFIG)")
	fs.StringVar(&o.alertCfg, "alerts", "", "serve's -alerts, so labels its rules match on are kept")
	fs.StringVar(&o.colonyConfig, "colony-config", os.Getenv("SWARMWATCH_COLONY_CONFIG"), "serve's -colony-config, so labels its homeostasis bands match on are kept (env SWARMWATCH_COLONY_CONFIG)")
	fs.StringVar(&o.keepLabels, "keep-metric-labels", os.Getenv("SWARMWATCH_KEEP_METRIC_LABELS"), "serve's -keep-metric-labels (env SWARMWATCH_KEEP_METRIC_LABELS)")
	fs.BoolVar(&o.vacuum, "vacuum", false, "afterwards rebuild the database file (VACUUM) so no free page keeps old bytes; needs free space about the size of the database")
	fs.BoolVar(&o.force, "force", false, "scrub even if this database was already scrubbed to the current policy")
	return fs
}

// runScrub re-applies the privacy policy to a database's existing rows
// (serve does this once on start; this command can also VACUUM). serve
// must be stopped.
func runScrub(ctx context.Context, args []string, stdout io.Writer) error {
	var o scrubOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("scrub", "unexpected argument %q", fs.Arg(0))
	}
	lock, err := datadir.Acquire(o.dataDir)
	if err != nil {
		return fmt.Errorf("%w (stop serve first)", err)
	}
	defer func() { _ = lock.Release() }()
	if o.db == "" {
		o.db = filepath.Join(o.dataDir, "swarmwatch.db")
	}
	if _, err := os.Stat(o.db); err != nil {
		return err
	}
	salt, err := readExistingSalt(o.dataDir, o.saltFile)
	if err != nil {
		return err
	}
	acfg, err := alert.LoadConfig(o.alertCfg)
	if err != nil {
		return fmt.Errorf("alerts: %w", err)
	}
	ccfg, err := colony.LoadConfig(o.colonyConfig)
	if err != nil {
		return fmt.Errorf("colony: %w", err)
	}
	var cc *cost.Config
	if o.costConfig != "" {
		if cc, err = cost.LoadConfig(o.costConfig); err != nil {
			return err
		}
	}
	st, err := sqlite.Open(ctx, o.db)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.CheckSalt(ctx, salt, false); err != nil {
		return fmt.Errorf("salt: %w", err)
	}
	p := redact.Policy{Salt: salt, KeepLabels: keepMetricLabels(o.keepLabels, acfg, ccfg, cc)}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	stats, err := scrubExisting(ctx, st, p, o.force, log)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "scrubbed: %d spans, %d events, %d metric points, %d rollups, %d alerts changed\n",
		stats.Spans, stats.Events, stats.MetricPoints, stats.Rollups, stats.Alerts+stats.AlertHistory)
	if o.vacuum {
		if err := st.Vacuum(ctx); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "vacuumed: the database file keeps no free pages")
	}
	fmt.Fprintln(stdout, "backups and pre-migration copies taken before this still hold the old values: replace them with a new backup")
	return nil
}
