package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/ligus"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// stdin is the stream `-facts -` reads (a variable for tests).
var stdin io.Reader = os.Stdin

// runLigus reads Ligus's content-free facts export (ligus.facts.v1) into
// the swarmwatch store (DESIGN.md §6.3). By default it runs
// `ligus facts export --jsonl --since <cursor>` every interval; -facts
// reads a JSONL file, a directory of export files, or stdin instead. It
// never opens Ligus's database.
type ligusOpts struct {
	bin, facts, dataDir, db, saltFile string
	interval, stale                   time.Duration
	once                              bool
}

func (o *ligusOpts) flags() *flag.FlagSet {
	fs := newFlagSet("ligus")
	fs.StringVar(&o.bin, "ligus", "ligus", "the Ligus CLI to run `facts export` with (its environment, e.g. LIGUS_DATA_DIR, passes through)")
	fs.StringVar(&o.facts, "facts", "", "read facts from this JSONL file, directory of *.jsonl export files, or - for stdin, instead of running the Ligus CLI")
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir(), "swarmwatch data directory (env SWARMWATCH_DATA_DIR)")
	fs.StringVar(&o.db, "db", "", "swarmwatch database (default <data-dir>/swarmwatch.db)")
	fs.StringVar(&o.saltFile, "salt-file", os.Getenv("SWARMWATCH_SALT_FILE"), "the identity-hash salt file, when serve uses -salt-file (env SWARMWATCH_SALT_FILE); the database must have been written under the same salt")
	fs.DurationVar(&o.interval, "interval", 5*time.Second, "how often to read new facts")
	fs.DurationVar(&o.stale, "stale", 10*time.Minute, "an unfinished reply whose output hasn't grown for this long is abandoned")
	fs.BoolVar(&o.once, "once", false, "read once, print a summary and exit")
	return fs
}

func runLigus(ctx context.Context, args []string, stdout io.Writer) error {
	var o ligusOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("ligus", "unexpected argument %q", fs.Arg(0))
	}
	bin, facts, dataDir, dbPath, interval, stale, once := &o.bin, &o.facts, &o.dataDir, &o.db, &o.interval, &o.stale, &o.once
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var src ligus.Source
	switch *facts {
	case "":
		src = &ligus.CommandSource{Bin: *bin}
	case "-":
		src = &ligus.ReaderSource{R: stdin, Label: "stdin"}
		*once = true
	default:
		p, err := filepath.Abs(*facts)
		if err != nil {
			return err
		}
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		if st.IsDir() {
			src = &ligus.DirSource{Path: p}
		} else {
			src = &ligus.FileSource{Path: p}
		}
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	if *dbPath == "" {
		*dbPath = filepath.Join(*dataDir, "swarmwatch.db")
	}
	if *facts != "" && *facts != "-" && sameFile(*facts, *dbPath) {
		return fmt.Errorf("-db %s is the facts file; the swarmwatch store must be a separate file", *dbPath)
	}
	salt, err := resolveSalt(*dataDir, o.saltFile)
	if err != nil {
		return fmt.Errorf("salt: %w", err)
	}
	st, err := sqlite.Open(ctx, *dbPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()
	// Ligus ids are pseudonymised with a key derived from the salt: under
	// another salt they would not join with what serve already stored.
	if err := st.CheckSalt(ctx, salt, false); err != nil {
		return fmt.Errorf("salt: %w", err)
	}

	x := &ligus.Exporter{
		Source: src, Out: pipeline.New(st, redact.Policy{Salt: salt}, log), Store: st, Runs: st,
		Mapper: ligus.NewMapper(ligus.MapperConfig{StaleAfter: *stale, HashKey: ligus.IdentKey(salt)}), Log: log,
	}
	if *once {
		n, err := x.Step(ctx)
		if err != nil {
			return err
		}
		counts := x.Mapper.Counts()
		kinds := make([]string, 0, len(counts))
		for k, c := range counts {
			if k == "" {
				k = "unknown"
			}
			kinds = append(kinds, fmt.Sprintf("%s=%d", k, c))
		}
		sort.Strings(kinds)
		fmt.Fprintf(stdout, "ligus: read %d facts from %s (%s; cursor %q)\n", n, src.Name(), strings.Join(kinds, " "), x.Position().Cursor)
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		for _, ws := range x.Mapper.Workspaces() {
			if err := enc.Encode(map[string]any{"workspace": ws, "dashboard": x.Mapper.Dashboard(ws, time.Now(), time.Local)}); err != nil {
				return err
			}
		}
		return nil
	}
	fmt.Fprintf(stdout, "swarmwatch ligus %s\n  facts %s\n  db    %s\n", version, src.Name(), *dbPath)
	err = x.Run(ctx, *interval)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// sameFile reports whether two paths name the same existing file (through
// symlinks, hard links or different spellings).
func sameFile(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}
