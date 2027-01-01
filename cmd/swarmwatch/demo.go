package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/calibrate"
	"github.com/langstroth-ai/swarmwatch/internal/datadir"
	"github.com/langstroth-ai/swarmwatch/internal/demo"
	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// demoCostFile is the cost config the demo writes into its data directory.
const demoCostFile = "demo-cost.json"

type demoOpts struct {
	dataDir, listen string
	open, loadOnly  bool
}

// defaultDemoDir is the demo's own data directory, never the real one.
func defaultDemoDir() string {
	if d := os.Getenv("SWARMWATCH_DEMO_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".swarmwatch-demo"
	}
	return filepath.Join(home, ".swarmwatch-demo")
}

func (o *demoOpts) flags() *flag.FlagSet {
	fs := newFlagSet("demo")
	fs.StringVar(&o.dataDir, "data-dir", defaultDemoDir(), "the demo's own data directory, separate from your real one (env SWARMWATCH_DEMO_DIR); its demo database is replaced on every start")
	fs.StringVar(&o.listen, "listen", "127.0.0.1:7327", "API and UI listen address (not serve's 7317, so both can run)")
	fs.BoolVar(&o.open, "open", false, "open the UI in the default browser once the demo is ready")
	fs.BoolVar(&o.loadOnly, "load-only", false, "load the demo database and exit without serving it (then: swarmwatch serve -data-dir <dir>)")
	return fs
}

func runDemo(ctx context.Context, args []string, stdout io.Writer) error {
	var o demoOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("demo", "unexpected argument %q", fs.Arg(0))
	}
	if err := checkDemoDir(o.dataDir); err != nil {
		return err
	}
	if err := os.MkdirAll(o.dataDir, 0o700); err != nil {
		return err
	}
	dbPath := filepath.Join(o.dataDir, "swarmwatch.db")
	costPath := filepath.Join(o.dataDir, demoCostFile)
	summary, err := loadDemo(ctx, o.dataDir, dbPath, costPath, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "demo: loaded synthetic data into %s (%s), re-anchored to now\n", dbPath, summary)
	if o.loadOnly {
		fmt.Fprintf(stdout, "Next: swarmwatch serve -data-dir %s -cost-config %s -otlp-grpc '' -otlp-http '' --open\n",
			shellQuote(o.dataDir), shellQuote(costPath))
		return nil
	}
	so := new(serveOpts)
	sfs := so.flags()
	sargs := []string{"-data-dir", o.dataDir, "-listen", o.listen, "-otlp-grpc", "", "-otlp-http", "", "-cost-config", costPath}
	if o.open {
		sargs = append(sargs, "-open")
	}
	if err := sfs.Parse(sargs); err != nil {
		return err
	}
	so.onReady = demoHeartbeats
	return serve(ctx, so, sfs, stdout)
}

// checkDemoDir refuses the real data directory and any directory whose
// database is not demo data: the demo replaces its database on every
// start and must never touch real data.
func checkDemoDir(dir string) error {
	abs := func(p string) string {
		a, err := filepath.Abs(p)
		if err != nil {
			return filepath.Clean(p)
		}
		if r, err := filepath.EvalSymlinks(a); err == nil {
			return r
		}
		return a
	}
	if abs(dir) == abs(defaultDataDir()) {
		return fmt.Errorf("demo: %s is your real data directory; the demo needs its own (-data-dir)", dir)
	}
	db := filepath.Join(dir, "swarmwatch.db")
	if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	ds, err := datasetOf(db)
	if err != nil {
		return fmt.Errorf("demo: %s: %w", db, err)
	}
	if ds != sqlite.DatasetDemo {
		return fmt.Errorf("demo: %s holds data that is not swarmwatch demo data; pick another -data-dir", db)
	}
	return nil
}

// datasetOf reads a database's dataset mark read-only: it runs before the
// data-directory lock, so it must neither migrate the file (and write a
// pre-migration copy) nor write to it while another process may.
func datasetOf(path string) (string, error) {
	return sqlite.ReadMetaReadOnly(context.Background(), path, sqlite.MetaDataset)
}

// loadDemo replaces the demo database with the embedded demo data, every
// timestamp shifted so the generator's anchor is now. It returns a short
// summary for the startup line.
func loadDemo(ctx context.Context, dataDir, dbPath, costPath string, now time.Time) (string, error) {
	lock, err := datadir.Acquire(dataDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Release() }()
	if err := removeDB(dbPath); err != nil {
		return "", err
	}
	cfg, err := demo.ReadFile(demo.CostFile)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(costPath, cfg, 0o600); err != nil {
		return "", err
	}
	x, err := demo.ReadExtras()
	if err != nil {
		return "", fmt.Errorf("demo data: %w", err)
	}
	shift := now.Sub(x.Anchor).Truncate(time.Second)
	at := func(t time.Time) time.Time {
		if t.IsZero() {
			return t
		}
		return t.Add(shift)
	}

	salt, err := resolveSalt(dataDir, "")
	if err != nil {
		return "", fmt.Errorf("salt: %w", err)
	}
	policy := redact.Policy{Salt: salt}
	st, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		return "", err
	}
	defer st.Close()
	// Mark it first: a database left half-loaded is still demo data.
	if err := st.SetMeta(ctx, sqlite.MetaDataset, sqlite.DatasetDemo); err != nil {
		return "", err
	}
	if err := st.CheckSalt(ctx, salt, false); err != nil {
		return "", err
	}
	eng, err := setupCost(ctx, st, costPath, policy, nil)
	if err != nil {
		return "", err
	}
	p := pipeline.New(ledger.Hook(st, eng.Writer), policy, nil)
	p.Calibration = st // the ledger hook hides these from New
	p.Queue = st
	p.Now = func() time.Time { return now }
	tel, err := demo.Open(demo.TelemetryFile)
	if err != nil {
		return "", err
	}
	err = ingest.Replay(ctx, tel, ingest.Shift{Sink: p, By: shift})
	tel.Close()
	if err != nil {
		return "", fmt.Errorf("demo telemetry: %w", err)
	}
	if err := p.Write(ctx, heartbeats(x.Hosts, now)); err != nil {
		return "", err
	}
	if err := eng.Writer.Flush(ctx); err != nil {
		return "", fmt.Errorf("ledger: %w", err)
	}
	// Price the hosts' energy now rather than a minute after serve starts.
	if err := eng.Writer.SettleEnergy(ctx); err != nil {
		return "", fmt.Errorf("ledger energy: %w", err)
	}

	// Plan windows belong to the demo plan's account.
	accounts, err := st.BillingAccounts(ctx)
	if err != nil {
		return "", err
	}
	acct := ""
	for _, a := range accounts {
		if a.Label == x.PlanAccount {
			acct = a.ID
		}
	}
	samples := make([]store.PlanSample, len(x.PlanSamples))
	for i, s := range x.PlanSamples {
		s.Time, s.ResetsAt, s.AccountID = at(s.Time), at(s.ResetsAt), acct
		samples[i] = s
	}
	if err := st.AppendPlanSamples(ctx, samples); err != nil {
		return "", err
	}

	for i := range x.Alerts {
		a := &x.Alerts[i]
		a.Since, a.FiredAt, a.Resolved, a.LastEval = at(a.Since), at(a.FiredAt), at(a.Resolved), at(a.LastEval)
	}
	for i := range x.AlertHistory {
		x.AlertHistory[i].At = at(x.AlertHistory[i].At)
	}
	if err := st.SaveAlerts(ctx, x.Alerts, nil, x.AlertHistory); err != nil {
		return "", err
	}

	cal, err := demo.ReadFile(demo.CalibrationFile)
	if err != nil {
		return "", err
	}
	reps, outs, err := calibrate.ReadOffline(bytes.NewReader(cal))
	if err != nil {
		return "", fmt.Errorf("demo calibration: %w", err)
	}
	for i := range reps {
		reps[i].Time = at(reps[i].Time)
	}
	for i := range outs {
		outs[i].Time = at(outs[i].Time)
	}
	if err := st.AppendSelfReports(ctx, reps); err != nil {
		return "", err
	}
	if err := st.AppendOutcomes(ctx, outs); err != nil {
		return "", err
	}
	if err := p.EvaluateStalls(ctx); err != nil {
		return "", err
	}
	roots, err := st.ListRuns(ctx, store.RunFilter{RootsOnly: true, Limit: 1000})
	if err != nil {
		return "", err
	}
	agents := map[string]bool{}
	all, err := st.ListRuns(ctx, store.RunFilter{Limit: 10000})
	if err != nil {
		return "", err
	}
	for _, r := range all {
		if r.AgentName != "" {
			agents[r.AgentName] = true
		}
	}
	return fmt.Sprintf("%d root runs, %d agents, %d hosts", len(roots), len(agents), len(x.Hosts)), nil
}

// heartbeats is one liveness heartbeat per demo host.
func heartbeats(hosts []string, now time.Time) model.Batch {
	var b model.Batch
	for _, h := range hosts {
		b.Events = append(b.Events, model.Event{Name: rungraph.EventHostHeartbeat, Runtime: "demo-swarm", Time: now,
			Attributes: map[string]string{rungraph.AttrHostID: h}})
	}
	return b
}

// demoHeartbeats keeps the demo hosts online while the demo runs (they
// would otherwise go offline 90 s after loading and strand the open work).
func demoHeartbeats(ctx context.Context, w batchWriter) {
	x, err := demo.ReadExtras()
	if err != nil || len(x.Hosts) == 0 {
		return
	}
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			_ = w.Write(ctx, heartbeats(x.Hosts, now))
		}
	}
}

// batchWriter is what onReady hooks write through (the pipeline).
type batchWriter interface {
	Write(ctx context.Context, b model.Batch) error
}
