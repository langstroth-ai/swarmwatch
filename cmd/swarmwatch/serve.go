package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/auth"
	"github.com/langstroth-ai/swarmwatch/internal/backup"
	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/datadir"
	"github.com/langstroth-ai/swarmwatch/internal/diskguard"
	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/retention"
	"github.com/langstroth-ai/swarmwatch/internal/scrape"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/ui"
)

// targetsFlag collects repeated -scrape name=url[,profile] flags.
type targetsFlag []scrape.Target

func (t *targetsFlag) String() string { return fmt.Sprint(*t) }

func (t *targetsFlag) Set(v string) error {
	name, rest, ok := strings.Cut(v, "=")
	if !ok || name == "" || rest == "" {
		return errors.New("want name=url[,profile]")
	}
	url, profile, _ := strings.Cut(rest, ",")
	if profile == "" {
		profile = "generic"
	}
	*t = append(*t, scrape.Target{Name: name, URL: url, Profile: profile})
	return nil
}

func defaultDataDir() string {
	if d := os.Getenv("SWARMWATCH_DATA_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".swarmwatch"
	}
	return filepath.Join(home, ".swarmwatch")
}

// minSaltLen is the shortest salt accepted from the salt file (the
// generated one is 32 hex characters).
const minSaltLen = 16

// loadSalt returns the per-install identity-hash salt, creating it once. A
// blank file is replaced; a short one is an error, never an empty or weak
// HMAC key.
func loadSalt(dir string) (string, error) {
	p := filepath.Join(dir, "salt")
	if b, err := os.ReadFile(p); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			if len(s) < minSaltLen {
				return "", fmt.Errorf("%s: salt shorter than %d characters", p, minSaltLen)
			}
			return s, nil
		}
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	s := hex.EncodeToString(buf)
	// Two processes starting at once (serve and swarmwatch ligus) must not
	// each keep their own salt. Write the salt to a temp file, then hard-link
	// it into place: the link either fails because a salt exists or appears
	// with its content, so no process ever reads a half-written file. (An
	// O_EXCL create followed by a write left a window in which another
	// process read the empty file, took it for an interrupted write and
	// replaced it with a different salt.)
	tmp, err := os.CreateTemp(dir, ".salt-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(s + "\n"); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return "", err
	}
	err = os.Link(tmp.Name(), p)
	if err == nil {
		return s, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	switch got := strings.TrimSpace(string(b)); {
	case len(got) >= minSaltLen:
		return got, nil // another process created it first
	case got == "":
		// A blank file, left by an interrupted write of an older version:
		// replace it, as before; CheckSalt still refuses a database written
		// under another salt.
		if err := os.Rename(tmp.Name(), p); err != nil {
			return "", err
		}
		return s, nil
	default:
		return "", fmt.Errorf("%s: salt shorter than %d characters", p, minSaltLen)
	}
}

// resolveSalt returns the salt from saltFile when set (a mounted Secret:
// read only, never created, so a missing file is an error rather than a
// silently new identity), else the data directory's salt file.
func resolveSalt(dataDir, saltFile string) (string, error) {
	if saltFile == "" {
		return loadSalt(dataDir)
	}
	b, err := os.ReadFile(saltFile)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if len(s) < minSaltLen {
		return "", fmt.Errorf("%s: salt shorter than %d characters", saltFile, minSaltLen)
	}
	return s, nil
}

// backupSpace refuses a backup the backup volume can't hold: a snapshot is
// at most the database plus its WAL, and the volume keeps a small margin.
func backupSpace(dbPath, dir string) error {
	var need uint64
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			need += uint64(fi.Size())
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	free, _, err := diskguard.Statfs(dir)
	if err != nil {
		return nil // unknown: try, the write reports a real failure
	}
	if margin := need/10 + 16<<20; free < need+margin {
		return fmt.Errorf("backup skipped: %d bytes free in %s, need about %d", free, dir, need+margin)
	}
	return nil
}

// endpointAliases maps each scrape target's host:port (and its configured
// aliases) to its name, so model calls that report server.address/port
// join the target's queue gauges.
func endpointAliases(targets []scrape.Target) map[string]string {
	out := map[string]string{}
	for _, t := range targets {
		if u, err := url.Parse(t.URL); err == nil && u.Host != "" {
			out[u.Host] = t.Name
		}
		for _, a := range t.Aliases {
			out[a] = t.Name
		}
	}
	return out
}

// selfHost is this machine's name, for scrape targets on a loopback URL.
// selfHost is this machine's name for loopback scrape targets: the same
// name env and wrap stamp on this machine's runs (SWARMWATCH_HOST_NAME,
// else the normalised OS hostname), so both land on one Hosts row.
func selfHost() string {
	if h := friendlyHost(os.Getenv(envHostName)); h != "" {
		return h
	}
	h, _ := os.Hostname()
	return hostattr.Normalize(h)
}

// serveOpts are serve's flags.
type serveOpts struct {
	dataDir         *string
	dbPath          *string
	listen          *string
	grpcAddr        *string
	httpAddr        *string
	token           *string
	tokenFile       *string
	tokensDir       *string
	apiToken        *string
	tlsCert         *string
	tlsKey          *string
	otlpInsecure    *bool
	otlpNoAuth      *bool
	advGRPC         *string
	advHTTP         *string
	saltFile        *string
	allowSaltChange *bool
	backupDir       *string
	backupEvery     *time.Duration
	backupKeep      *int
	noPreMigrate    *bool
	noIntegrity     *bool
	minFree         *string
	minFreePct      *float64
	shutdownDelay   *time.Duration
	shutdownTimeout *time.Duration
	maxInFlight     *int
	maxBody         *string
	tokenReload     *time.Duration
	interval        *time.Duration
	debounce        *time.Duration
	stallAfter      *time.Duration
	costConfig      *string
	alertCfg        *string
	claimsEvery     *time.Duration
	alertEvery      *time.Duration
	retainRaw       *time.Duration
	scrapeConfig    *string
	colonyConfig    *string
	hostsConfig     *string
	allowedHosts    *string
	keepLabels      *string
	open            *bool
	// onReady, set by demo, runs once the server is ready with the
	// pipeline to write through (not a flag).
	onReady func(ctx context.Context, w batchWriter)
	auth    authFlags
	targets targetsFlag
}

func (o *serveOpts) flags() *flag.FlagSet {
	fs := newFlagSet("serve")
	o.dataDir = fs.String("data-dir", defaultDataDir(), "directory for the database and salt (env SWARMWATCH_DATA_DIR)")
	o.dbPath = fs.String("db", "", "SQLite database path (default <data-dir>/swarmwatch.db; ':memory:' for ephemeral)")
	o.listen = fs.String("listen", "127.0.0.1:7317", "API and UI listen address")
	o.grpcAddr = fs.String("otlp-grpc", "127.0.0.1:4317", "OTLP/gRPC listen address (empty disables)")
	o.httpAddr = fs.String("otlp-http", "127.0.0.1:4318", "OTLP/HTTP listen address (empty disables)")
	o.token = fs.String("token", os.Getenv("SWARMWATCH_INGEST_TOKEN"), "require this bearer token on OTLP ingest, 32+ characters (env SWARMWATCH_INGEST_TOKEN)")
	o.tokenFile = fs.String("token-file", os.Getenv("SWARMWATCH_INGEST_TOKEN_FILE"), "read the ingest token from this file, when -token is unset (env SWARMWATCH_INGEST_TOKEN_FILE)")
	o.tokensDir = fs.String("tokens-dir", os.Getenv("SWARMWATCH_INGEST_TOKENS_DIR"), "per-source ingest tokens: each file in this directory is one source (file name) and its token (contents, 32+ characters); a mounted Kubernetes Secret works as is. An empty or invalid file is skipped (that source is refused) (env SWARMWATCH_INGEST_TOKENS_DIR)")
	o.apiToken = fs.String("api-token", os.Getenv("SWARMWATCH_API_TOKEN"), "bearer token required on API writes (POST/PUT/PATCH/DELETE), 32+ characters; writes are refused on a non-loopback -listen without one (env SWARMWATCH_API_TOKEN)")
	o.tlsCert = fs.String("otlp-tls-cert", os.Getenv("SWARMWATCH_OTLP_TLS_CERT"), "TLS certificate (PEM) for OTLP ingest (env SWARMWATCH_OTLP_TLS_CERT)")
	o.tlsKey = fs.String("otlp-tls-key", os.Getenv("SWARMWATCH_OTLP_TLS_KEY"), "TLS key (PEM) for OTLP ingest (env SWARMWATCH_OTLP_TLS_KEY)")
	o.otlpInsecure = fs.Bool("otlp-insecure", os.Getenv("SWARMWATCH_OTLP_INSECURE") == "1", "allow plaintext OTLP on a non-loopback address, e.g. behind a TLS-terminating proxy or inside a cluster network (env SWARMWATCH_OTLP_INSECURE=1)")
	o.advGRPC = fs.String("otlp-advertise-grpc", os.Getenv("SWARMWATCH_OTLP_ADVERTISE_GRPC"), "the OTLP/gRPC URL senders should use (e.g. https://hub.example.lan:4317, or a Service DNS name); shown by the UI's connect commands instead of the listen address (env SWARMWATCH_OTLP_ADVERTISE_GRPC)")
	o.advHTTP = fs.String("otlp-advertise-http", os.Getenv("SWARMWATCH_OTLP_ADVERTISE_HTTP"), "the OTLP/HTTP base URL senders should use (e.g. https://hub.example.lan:4318); shown by the UI's connect commands instead of the listen address (env SWARMWATCH_OTLP_ADVERTISE_HTTP)")
	o.otlpNoAuth = fs.Bool("otlp-no-auth", os.Getenv("SWARMWATCH_OTLP_NO_AUTH") == "1", "allow OTLP without -token on a non-loopback address, e.g. behind an authenticating proxy (env SWARMWATCH_OTLP_NO_AUTH=1)")
	o.saltFile = fs.String("salt-file", os.Getenv("SWARMWATCH_SALT_FILE"), "read the identity-hash salt from this file (e.g. a mounted Secret, so it survives losing the data volume) instead of <data-dir>/salt (env SWARMWATCH_SALT_FILE)")
	o.allowSaltChange = fs.Bool("allow-salt-change", false, "start even though the salt differs from the one the database was written with; identity hashes before and after will not join")
	o.backupDir = fs.String("backup-dir", os.Getenv("SWARMWATCH_BACKUP_DIR"), "write scheduled backups (database snapshot + salt) here; empty disables (env SWARMWATCH_BACKUP_DIR)")
	o.backupEvery = fs.Duration("backup-interval", 6*time.Hour, "time between scheduled backups, measured from the newest backup in -backup-dir")
	o.backupKeep = fs.Int("backup-keep", 7, "scheduled backups to keep in -backup-dir")
	o.noPreMigrate = fs.Bool("no-pre-migration-backup", false, "apply pending schema migrations without first writing <db>.pre-migrate-*.db next to the database")
	o.noIntegrity = fs.Bool("no-integrity-check", false, "skip PRAGMA quick_check on start")
	o.minFree = fs.String("min-free-disk", "256MiB", "refuse ingest (retryably) while the data volume has less free space than this or -min-free-disk-percent, whichever is larger; 0 disables")
	o.minFreePct = fs.Float64("min-free-disk-percent", 0, "free-space threshold as a percentage of the data volume (see -min-free-disk; the chart sets 5); 0 disables")
	o.shutdownDelay = fs.Duration("shutdown-delay", 0, "on SIGTERM, report not-ready (/api/v1/readyz) for this long before refusing connections, so load balancers stop routing first (the chart sets 5s)")
	o.shutdownTimeout = fs.Duration("shutdown-timeout", 20*time.Second, "on SIGTERM, how long in-flight requests and the final assembly and ledger flush may take")
	o.maxInFlight = fs.Int("otlp-max-inflight", ingest.DefaultMaxInFlight, "concurrent OTLP export requests admitted; more get a retryable 503 / UNAVAILABLE. Worst-case ingest memory is about max-inflight x max-body x 16")
	o.maxBody = fs.String("otlp-max-body", "32MiB", "largest OTLP request (after decompression); larger ones are refused with 413 / RESOURCE_EXHAUSTED")
	o.tokenReload = fs.Duration("token-reload-interval", 10*time.Second, "re-read -token-file and -tokens-dir this often and apply added or revoked tokens without a restart (0 disables)")
	o.interval = fs.Duration("scrape-interval", 15*time.Second, "scrape interval")
	o.debounce = fs.Duration("assemble-debounce", time.Second, "coalesce run-graph assembly per session over this interval (0 = after every batch)")
	o.stallAfter = fs.Duration("stall-after", 5*time.Minute, "an open run with no progress for this long is stalled")
	o.costConfig = fs.String("cost-config", os.Getenv("SWARMWATCH_COST_CONFIG"), "cost engine config (JSON: plans, accounts, hosts, tariffs; env SWARMWATCH_COST_CONFIG)")
	o.alertCfg = fs.String("alerts", "", "alert config file (JSON: rules, webhooks, ntfy); default built-in rules, no notifiers")
	o.claimsEvery = fs.Duration("claims-interval", time.Minute, "how often unsettled claims are re-checked against the event log (0 disables)")
	o.alertEvery = fs.Duration("alert-interval", 30*time.Second, "alert evaluation interval (0 disables alerting)")
	o.auth.register(fs)
	fs.Var(&o.targets, "scrape", "scrape target name=url[,profile]; repeatable (profiles: "+strings.Join(scrape.Profiles, ", ")+")")
	o.retainRaw = fs.Duration("retention", store.DefaultRetention.Raw, "keep raw spans, events and metric points this long (0 keeps forever); metrics stay as 1m/1h rollups")
	o.scrapeConfig = fs.String("scrape-config", "", "JSON file of scrape targets (see internal/scrape/config.go); adds to -scrape")
	o.colonyConfig = fs.String("colony-config", os.Getenv("SWARMWATCH_COLONY_CONFIG"), "colony views config (JSON; see internal/colony/config.go; env SWARMWATCH_COLONY_CONFIG)")
	o.hostsConfig = fs.String("hosts-config", os.Getenv("SWARMWATCH_HOSTS_CONFIG"), "host names config (JSON: \"sources\" maps a per-source ingest token's name to the host its records come from when they name none; \"aliases\" maps a display name to a machine's other names; see swarmwatch help agents; env SWARMWATCH_HOSTS_CONFIG)")
	o.allowedHosts = fs.String("allowed-hosts", os.Getenv("SWARMWATCH_ALLOWED_HOSTS"), "Host names (host or host:port, comma-separated) the API/UI and a loopback OTLP/HTTP listener answer on besides loopback names (and, for a non-loopback -listen in -auth-mode none, IP addresses): the names a port-forward, Service or reverse proxy in front uses. Other names are refused (421) so DNS-rebinding pages cannot read or post without credentials (env SWARMWATCH_ALLOWED_HOSTS)")
	o.keepLabels = fs.String("keep-metric-labels", os.Getenv("SWARMWATCH_KEEP_METRIC_LABELS"), "comma-separated metric label names to keep besides the built-in allowlist (labels your power metrics, alert rules and homeostasis bands match on are kept automatically); every other label is dropped on ingest (env SWARMWATCH_KEEP_METRIC_LABELS)")
	o.open = fs.Bool("open", false, "open the UI in the default browser once the server is ready")
	return fs
}

func runServe(ctx context.Context, args []string, stdout io.Writer) error {
	o := new(serveOpts)
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("serve", "unexpected argument %q", fs.Arg(0))
	}
	return serve(ctx, o, fs, stdout)
}

// serve runs the server with parsed options (runServe, and runDemo after
// it has loaded the demo data).
func serve(ctx context.Context, o *serveOpts, fs *flag.FlagSet, stdout io.Writer) error {
	// stop ends the server from inside (the demo's Clear button) the same
	// way SIGTERM does.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	dataDir := o.dataDir
	dbPath := o.dbPath
	listen := o.listen
	grpcAddr := o.grpcAddr
	httpAddr := o.httpAddr
	token := o.token
	tokenFile := o.tokenFile
	tokensDir := o.tokensDir
	apiToken := o.apiToken
	tlsCert := o.tlsCert
	tlsKey := o.tlsKey
	otlpInsecure := o.otlpInsecure
	otlpNoAuth := o.otlpNoAuth
	saltFile := o.saltFile
	allowSaltChange := o.allowSaltChange
	backupDir := o.backupDir
	backupEvery := o.backupEvery
	backupKeep := o.backupKeep
	noPreMigrate := o.noPreMigrate
	noIntegrity := o.noIntegrity
	minFree := o.minFree
	minFreePct := o.minFreePct
	shutdownDelay := o.shutdownDelay
	shutdownTimeout := o.shutdownTimeout
	maxInFlight := o.maxInFlight
	maxBody := o.maxBody
	tokenReload := o.tokenReload
	interval := o.interval
	debounce := o.debounce
	stallAfter := o.stallAfter
	costConfig := o.costConfig
	alertCfg := o.alertCfg
	claimsEvery := o.claimsEvery
	alertEvery := o.alertEvery
	retainRaw := o.retainRaw
	scrapeConfig := o.scrapeConfig
	colonyConfig := o.colonyConfig
	af, targets := &o.auth, o.targets
	if *apiToken != "" && len(*apiToken) < auth.MinTokenLen {
		return fmt.Errorf("-api-token: shorter than %d characters (generate one with: openssl rand -hex 24)", auth.MinTokenLen)
	}
	authMode, err := af.check(ingest.IsLoopback(*listen), *apiToken)
	if err != nil {
		return err
	}
	advGRPC, err := parseAdvertise("otlp-advertise-grpc", *o.advGRPC)
	if err != nil {
		return usageError{cmd: "serve", err: err}
	}
	advHTTP, err := parseAdvertise("otlp-advertise-http", *o.advHTTP)
	if err != nil {
		return usageError{cmd: "serve", err: err}
	}
	var hostsCfg *hostattr.Config
	if *o.hostsConfig != "" {
		if hostsCfg, err = hostattr.Load(*o.hostsConfig); err != nil {
			return err
		}
	}
	if *scrapeConfig != "" {
		cfg, err := scrape.LoadConfig(*scrapeConfig)
		if err != nil {
			return err
		}
		targets = append(targets, cfg.ScrapeTargets()...)
		if cfg.Interval > 0 && !flagSet(fs, "scrape-interval") {
			*interval = time.Duration(cfg.Interval)
		}
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	lock, err := datadir.Acquire(*dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	if changed, err := datadir.Tighten(*dataDir); err != nil {
		log.Warn("data directory: could not make it private", "dir", *dataDir, "err", err)
	} else if changed {
		log.Info("data directory made private to its owner (0700)", "dir", *dataDir)
	}
	if *dbPath == "" {
		*dbPath = filepath.Join(*dataDir, "swarmwatch.db")
	}
	salt, err := resolveSalt(*dataDir, *saltFile)
	if err != nil {
		return fmt.Errorf("salt: %w", err)
	}
	authn, err := af.build(authMode, salt, log)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	go authn.Run(ctx)
	st, err := sqlite.OpenWith(ctx, *dbPath, sqlite.Options{NoPreMigrationBackup: *noPreMigrate, NoIntegrityCheck: *noIntegrity})
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()
	if err := st.CheckSalt(ctx, salt, *allowSaltChange); err != nil {
		return fmt.Errorf("salt: %w", err)
	}
	dataset, err := st.Meta(ctx, sqlite.MetaDataset)
	if err != nil {
		return err
	}
	demo := dataset == sqlite.DatasetDemo
	if demo && (*grpcAddr != "" || *httpAddr != "" || len(targets) > 0) {
		// Real telemetry mixed into synthetic data would be shown as demo
		// data, and deleted with it by the demo's Clear button.
		return fmt.Errorf("%s holds swarmwatch demo data: serve it without receivers or scrapers (-otlp-grpc '' -otlp-http '', as swarmwatch demo does), or use another -data-dir for real telemetry", *dbPath)
	}
	minFreeBytes, err := diskguard.ParseBytes(*minFree)
	if err != nil {
		return fmt.Errorf("-min-free-disk: %w", err)
	}
	disk := &diskguard.Guard{Path: filepath.Dir(*dbPath), MinFreeBytes: minFreeBytes, MinFreePercent: *minFreePct}
	if *dbPath == ":memory:" {
		disk.Path = *dataDir
	}
	if err := disk.Validate(); err != nil {
		return fmt.Errorf("-min-free-disk-percent: %w", err)
	}
	disk.Check()
	if err := disk.Err(); err != nil {
		log.Warn("disk guard: cannot read free space; ingest is not guarded", "err", err)
	}
	go disk.Run(ctx, 5*time.Second, func(low bool, free uint64) {
		if low {
			log.Error("disk space low: refusing ingest (senders retry) until space is freed", "free_bytes", free, "path", disk.Path)
		} else {
			log.Info("disk space recovered: accepting ingest", "free_bytes", free)
		}
	})
	acfg, err := alert.LoadConfig(*alertCfg)
	if err != nil {
		return fmt.Errorf("alerts: %w", err)
	}
	ccfg, err := colony.LoadConfig(*colonyConfig)
	if err != nil {
		return fmt.Errorf("colony: %w", err)
	}
	policy := redact.Policy{Salt: salt}
	eng, err := setupCost(ctx, st, *costConfig, policy, log)
	if err != nil {
		return err
	}
	policy.KeepLabels = keepMetricLabels(*o.keepLabels, acfg, ccfg, eng.API.Config)
	scrubbed, err := scrubExisting(ctx, st, policy, false, log)
	if err != nil {
		return err
	}
	vacuumAfterScrub(ctx, st, *dbPath, scrubbed, log)
	pipe := pipeline.New(ledger.Hook(st, eng.Writer), policy, log)
	pipe.Calibration = st // the ledger hook hides it from New
	pipe.Queue = st       // likewise
	pipe.Debounce = *debounce
	pipe.Stall.StallAfter = *stallAfter
	pipe.EndpointAliases = endpointAliases(targets)
	pipe.Admit = disk.Admit
	if n, err := pipe.Recover(ctx); err != nil {
		log.Error("crash recovery: reassembling pending sessions", "err", err)
	} else if n > 0 {
		log.Info("crash recovery: sessions stored but not assembled are queued for assembly", "sessions", n)
	}
	// The assembler and the ledger outlive the signal: they stop only
	// after the receivers have drained, then flush (graceful shutdown).
	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	pipeDone, ledgerDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(pipeDone); pipe.Run(work) }()
	go func() {
		defer close(ledgerDone)
		if err := eng.Writer.Backfill(work, time.Now().Add(-31*24*time.Hour)); err != nil {
			log.Warn("ledger backfill", "err", err)
		}
		eng.Writer.Run(work)
	}()
	defer func() { stopWork(); <-pipeDone; <-ledgerDone }() // error paths: flush before the store closes

	tw := &tokenWatcher{Literal: *token, File: *tokenFile, Dir: *tokensDir, Log: log}
	initTok, tokens, err := tw.load()
	if err != nil {
		return fmt.Errorf("ingest tokens: %w", err)
	}
	if len(tokens) > 0 {
		log.Info("per-source ingest tokens loaded", "sources", len(tokens))
	}
	if hostsCfg != nil {
		log.Info("host names config loaded", "token_hosts", len(hostsCfg.Sources), "aliases", len(hostsCfg.Aliases))
		for _, src := range sortedKeys(hostsCfg.Sources) {
			if _, ok := tokens[src]; !ok {
				log.Warn("host names config: no per-source token with this name (yet); its host applies once one exists", "source", src)
			}
		}
	}
	maxBodyBytes, err := diskguard.ParseBytes(*maxBody)
	if err != nil || maxBodyBytes == 0 {
		return fmt.Errorf("-otlp-max-body: bad size %q", *maxBody)
	}
	recv := ingest.New(ingest.Config{GRPCAddr: *grpcAddr, MaxInFlight: *maxInFlight, MaxBodyBytes: int64(maxBodyBytes), HTTPAddr: *httpAddr, Token: initTok, Tokens: tokens,
		TLSCertFile: *tlsCert, TLSKeyFile: *tlsKey, AllowInsecure: *otlpInsecure, AllowNoToken: *otlpNoAuth,
		Admit: disk.Admit, Resource: hostsCfg.Stamp, AllowedHosts: append(auth.SplitList(*o.allowedHosts), authn.PinnedHosts()...)}, pipe, log)
	if err := recv.Start(); err != nil {
		return err
	}
	defer recv.Shutdown(context.Background())
	tw.Apply = recv.SetTokens
	tw.Prime(initTok, tokens)
	go tw.Run(ctx, *tokenReload)

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	col := &colony.Service{Store: st, Config: ccfg, PlanWindows: eng.PlanWindows, Log: log}
	var backups *backup.Runner
	if *backupDir != "" && *dbPath != ":memory:" && *backupEvery > 0 {
		backups = &backup.Runner{DBPath: *dbPath, Salt: salt, Dir: *backupDir, Version: version,
			Interval: *backupEvery, Keep: *backupKeep, Log: log,
			Precheck: func() error { return backupSpace(*dbPath, *backupDir) }}
		backups.Init()
	}
	disp := &alert.Dispatcher{Notifiers: acfg.Notifiers(), Log: log}
	self := &selfSource{recv: recv, st: st, disk: disk, backups: backups}
	if *alertEvery > 0 {
		disp.Start(ctx)
		self.disp = disp
	}
	var ready atomic.Bool
	// /metrics (with the self-metrics) is served inside the API handler so
	// it sits behind the same authentication: viewer or the metrics token.
	var cleared atomic.Bool
	setup := &api.Setup{Demo: demo, IngestToken: initTok != "" || len(tokens) > 0}
	fillOTLPSetup(setup, recv.Addrs(), *tlsCert != "", advGRPC, advHTTP)
	var clearDemo func()
	if demo && *dbPath != ":memory:" {
		clearDemo = func() {
			log.Info("demo: clear requested; stopping and deleting the demo data")
			cleared.Store(true)
			stop()
		}
	}
	handler := (&api.Server{Store: st, UI: ui.Assets(), Version: version, Log: log, Cost: eng.API,
		Colony: &api.ColonyAPI{Svc: col}, WriteToken: *apiToken, RequireWriteToken: !ingest.IsLoopback(*listen),
		Auth: authn, Ready: ready.Load, Setup: setup, ClearDemo: clearDemo, Endpoints: api.EndpointCatalog(targets, selfHost()), Hosts: hostsCfg,
		Metrics: metrics.Handler(st, metrics.Config{Version: version, PlanWindows: eng.PlanWindows,
			Extra: metrics.Combine(col.Samples, self.Samples)}, log)}).Handler()
	// DNS rebinding: a listener that answers without credentials answers
	// only on names it knows.
	knownHosts := append(auth.SplitList(*o.allowedHosts), authn.PinnedHosts()...)
	switch {
	case ingest.IsLoopback(*listen):
		handler = api.RequireLoopbackHost(handler, knownHosts...)
	case authMode == auth.ModeNone:
		handler = api.RequireKnownHost(handler, knownHosts...)
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second, // slow bodies on the write endpoints
		WriteTimeout:      2 * time.Minute,  // /metrics and wide colony views
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server", "err", err)
		}
	}()
	if backups != nil {
		go backups.Run(ctx)
	}
	pol := store.DefaultRetention
	pol.Raw = *retainRaw
	if dataset != "" && pol.Raw > 0 {
		// Fixture and demo databases are kept whole: pruning by age would
		// delete what was just loaded (replay without -shift-to-now).
		log.Info("retention: raw data is kept (this database holds "+dataset+" data)", "dataset", dataset)
		pol.Raw = 0
	}
	go (&retention.Runner{Store: st, Policy: pol, Log: log}).Run(ctx)
	if *alertEvery > 0 {
		go (&alert.Engine{Source: st, Rules: acfg.Rules, Notifiers: disp.Notifiers, Dispatcher: disp, PlanWindows: eng.PlanWindows, Log: log,
			Colony: col, Muter: col}).Run(ctx, *alertEvery)
	}
	go verifyClaims(ctx, claims.Verifier{Store: st}, *claimsEvery, log)
	if len(targets) > 0 {
		go (&scrape.Scraper{Targets: targets, Interval: *interval, Out: pipe, Log: log}).Run(ctx)
	}
	// Ready before the banner: scripts and tests treat the printed ui/api
	// address as the signal that serve is up and query it right away.
	ready.Store(true)
	otlpAddrs := strings.Join(recv.Addrs(), " ")
	if otlpAddrs == "" {
		otlpAddrs = "off"
	}
	fmt.Fprintf(stdout, "swarmwatch %s\n  ui/api  http://%s\n  metrics http://%s/metrics\n  otlp    %s\n  db      %s\n  auth    %s\n",
		version, ln.Addr(), ln.Addr(), otlpAddrs, *dbPath, authMode)
	uiURL := browserURL(ln.Addr().String())
	hasRuns := true
	if runs, err := st.ListRuns(ctx, store.RunFilter{RootsOnly: true, Limit: 1}); err == nil {
		hasRuns = len(runs) > 0
	}
	writeNext(stdout, nextInfo{ui: uiURL, grpc: setup.OTLPGRPCURL, http: setup.OTLPHTTPURL, reach: setup.Reach, demo: demo,
		empty: !hasRuns, token: setup.IngestToken, opened: *o.open, dataDir: *dataDir})

	if o.onReady != nil {
		go o.onReady(ctx, pipe)
	}
	if *o.open {
		if err := openBrowser(uiURL); err != nil {
			log.Warn("could not open a browser; open the UI yourself", "url", uiURL, "err", err)
		}
	}

	<-ctx.Done()
	err = gracefulShutdown(shutdownPlan{
		log: log, ready: &ready, delay: *shutdownDelay, timeout: *shutdownTimeout,
		stopIngest: recv.Shutdown, stopAPI: srv.Shutdown, stopWork: stopWork,
		workDone: []<-chan struct{}{pipeDone, ledgerDone}, checkpoint: st.Checkpoint,
	})
	if cleared.Load() {
		stopWork()
		<-pipeDone
		<-ledgerDone
		st.Close()
		if rmErr := removeDB(*dbPath); rmErr != nil {
			return fmt.Errorf("demo: delete %s: %w", *dbPath, rmErr)
		}
		fmt.Fprintf(stdout, "Demo cleared: deleted %s.\nNext: swarmwatch serve --open   (your own server, for your own agents)\n", *dbPath)
	}
	return err
}

// removeDB deletes a SQLite database and its WAL and shared-memory files.
func removeDB(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// shutdownPlan is the ordered SIGTERM sequence (docs/adr/0006-resilience.md).
type shutdownPlan struct {
	log        *slog.Logger
	ready      *atomic.Bool
	delay      time.Duration
	timeout    time.Duration
	stopIngest func(context.Context)
	stopAPI    func(context.Context) error
	stopWork   func()
	workDone   []<-chan struct{}
	checkpoint func(context.Context) error
}

// gracefulShutdown: not ready → drain delay → stop accepting and finish
// in-flight requests → flush assembly and ledger → checkpoint the WAL. The
// whole sequence after the delay is bounded by timeout; anything cut off
// is recovered on the next start (the assembly queue is persisted).
func gracefulShutdown(p shutdownPlan) error {
	p.ready.Store(false)
	p.log.Info("shutting down: draining", "delay", p.delay, "timeout", p.timeout)
	if p.delay > 0 {
		time.Sleep(p.delay)
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	p.stopIngest(ctx)
	apiErr := p.stopAPI(ctx)
	p.stopWork()
	for _, ch := range p.workDone {
		select {
		case <-ch:
		case <-ctx.Done():
			p.log.Warn("shutdown: assembly or ledger flush did not finish in time; pending sessions are reassembled on the next start")
		}
	}
	if err := p.checkpoint(context.Background()); err != nil {
		p.log.Warn("shutdown: WAL checkpoint", "err", err)
	}
	p.log.Info("shutdown complete")
	if errors.Is(apiErr, context.DeadlineExceeded) {
		return nil // the API's slow readers were cut off; nothing is lost
	}
	return apiErr
}

// verifyClaims re-checks unsettled claims every interval until ctx ends.
func verifyClaims(ctx context.Context, v claims.Verifier, every time.Duration, log *slog.Logger) {
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			changed, err := v.Check(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					log.Warn("claims: verify", "err", err)
				}
				continue
			}
			if len(changed) > 0 {
				log.Info("claims: verdicts", "changed", len(changed))
			}
		}
	}
}

// flagSet reports whether the named flag was given on the command line.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// readTokenFile reads a secret from a file, trimming surrounding whitespace.
// An empty file is an error: it would silently turn authentication off.
func readTokenFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return t, nil
}

// minIngestTokenLen is the shortest ingest token accepted (openssl rand
// -hex 16: 128 bits), like auth.MinTokenLen for API tokens.
const minIngestTokenLen = 32

// checkIngestToken refuses a token too short to resist guessing or one
// holding whitespace (two tokens pasted into one file).
func checkIngestToken(what, t string) error {
	if len(t) < minIngestTokenLen {
		return fmt.Errorf("%s: token shorter than %d characters (generate one with: openssl rand -hex 24)", what, minIngestTokenLen)
	}
	if strings.ContainsFunc(t, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return fmt.Errorf("%s: the token holds whitespace or a second line", what)
	}
	return nil
}

// readTokensDir loads per-source tokens: one regular file per source, named
// after it. Hidden entries (a mounted Secret's ..data links) are skipped. A
// bad file (empty, too short, unreadable) is skipped and reported in errs,
// so emptying one source's file revokes that source instead of freezing
// the whole set; only a directory with no valid token at all is an error.
func readTokensDir(dir string) (map[string]string, []error, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]string{}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err != nil || fi.IsDir() {
			continue
		}
		t, err := readTokenFile(p)
		if err == nil {
			err = checkIngestToken(name, t)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out[name] = t
	}
	if len(out) == 0 {
		return nil, errs, fmt.Errorf("%s holds no valid tokens", dir)
	}
	return out, errs, nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
