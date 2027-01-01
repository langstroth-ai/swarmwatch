package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// runCalibrate imports offline calibration data (PLAN.md WS7): a fixed task
// set run through a judge-graded benchmark harness, one JSON object per line
// (calibrate.OfflineItem). It lands as source=offline and never mixes with
// live outcomes.
type calibrateOpts struct{ dataDir, db string }

func (o *calibrateOpts) flags() *flag.FlagSet {
	fs := newFlagSet("calibrate")
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir(), "swarmwatch data directory (env SWARMWATCH_DATA_DIR)")
	fs.StringVar(&o.db, "db", "", "swarmwatch database (default <data-dir>/swarmwatch.db)")
	return fs
}

func runCalibrate(ctx context.Context, args []string, stdout io.Writer) error {
	var o calibrateOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if subHelpRequested(stdout, "calibrate", fs.Args()) {
		return flag.ErrHelp
	}
	if fs.Arg(0) != "import" || fs.NArg() < 2 {
		return usagef("calibrate", "want: import FILE...")
	}
	dataDir, dbPath := &o.dataDir, &o.db
	if *dbPath == "" {
		if err := os.MkdirAll(*dataDir, 0o700); err != nil {
			return err
		}
		*dbPath = filepath.Join(*dataDir, "swarmwatch.db")
	}
	st, err := sqlite.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, name := range fs.Args()[1:] {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		reps, outs, err := calibrate.ReadOffline(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := st.AppendSelfReports(ctx, reps); err != nil {
			return err
		}
		if err := st.AppendOutcomes(ctx, outs); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: imported %d offline items\n", name, len(reps))
	}
	return nil
}
