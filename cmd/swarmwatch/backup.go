package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/backup"
	"github.com/langstroth-ai/swarmwatch/internal/datadir"
)

// runBackup writes one backup (database snapshot + salt) of a data
// directory. It works while serve is running.
type backupOpts struct {
	dataDir, db, saltFile, out string
	keep                       int
}

func (o *backupOpts) flags() *flag.FlagSet {
	fs := newFlagSet("backup")
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir(), "data directory to back up (env SWARMWATCH_DATA_DIR)")
	fs.StringVar(&o.db, "db", "", "database path (default <data-dir>/swarmwatch.db)")
	fs.StringVar(&o.saltFile, "salt-file", os.Getenv("SWARMWATCH_SALT_FILE"), "salt file, when serve uses -salt-file (env SWARMWATCH_SALT_FILE)")
	fs.StringVar(&o.out, "out", "", "directory to write the backup into (required)")
	fs.IntVar(&o.keep, "keep", 0, "after writing, keep only the newest N backups in -out (0 keeps all)")
	return fs
}

func runBackup(ctx context.Context, args []string, stdout io.Writer) error {
	var o backupOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("backup", "unexpected argument %q", fs.Arg(0))
	}
	dataDir, dbPath, saltFile, out, keep := &o.dataDir, &o.db, &o.saltFile, &o.out, &o.keep
	if *out == "" {
		return usagef("backup", "-out is required")
	}
	if *dbPath == "" {
		*dbPath = filepath.Join(*dataDir, "swarmwatch.db")
	}
	salt, err := readExistingSalt(*dataDir, *saltFile)
	if err != nil {
		return err
	}
	dir, m, err := backup.Create(ctx, *dbPath, salt, *out, version, time.Now())
	if err != nil {
		return err
	}
	if *keep > 0 {
		if err := backup.Prune(*out, *keep); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(stdout, "%s\t%d bytes\tschema %v\n", dir, m.DBBytes, m.Schema)
	return err
}

// readExistingSalt reads the salt without ever creating one: a backup
// without the salt its hashes were made with is not restorable.
func readExistingSalt(dataDir, saltFile string) (string, error) {
	p := saltFile
	if p == "" {
		p = filepath.Join(dataDir, "salt")
	}
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("salt: %w", err)
	}
	return resolveSalt(dataDir, p)
}

// runRestore installs a backup into a data directory. serve must be
// stopped (the data-directory lock is checked).
type restoreOpts struct {
	dataDir, db, from, once string
	force, verify           bool
}

func (o *restoreOpts) flags() *flag.FlagSet {
	fs := newFlagSet("restore")
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir(), "data directory to restore into (env SWARMWATCH_DATA_DIR)")
	fs.StringVar(&o.db, "db", "", "database path (default <data-dir>/swarmwatch.db)")
	fs.StringVar(&o.from, "from", "", "a backup directory, or a directory of backups (the newest is used); required")
	fs.BoolVar(&o.force, "force", false, "replace an existing database (it is moved aside, not deleted)")
	fs.BoolVar(&o.verify, "verify", false, "only verify the backup")
	fs.StringVar(&o.once, "once", "", "restore only if no restore with this id was done in -data-dir before (for init containers: a restart must not restore again)")
	return fs
}

func runRestore(ctx context.Context, args []string, stdout io.Writer) error {
	var o restoreOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("restore", "unexpected argument %q", fs.Arg(0))
	}
	dataDir, dbPath, from, force, verifyOnly, once := &o.dataDir, &o.db, &o.from, &o.force, &o.verify, &o.once
	if *from == "" {
		return usagef("restore", "-from is required")
	}
	dir, err := backup.Resolve(*from)
	if err != nil {
		return err
	}
	if *verifyOnly {
		m, err := backup.Verify(ctx, dir)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "ok\t%s\t%s\tschema %v\n", dir, m.Created.Format(time.RFC3339), m.Schema)
		return err
	}
	if *dbPath == "" {
		*dbPath = filepath.Join(*dataDir, "swarmwatch.db")
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	lock, err := datadir.Acquire(*dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	var marker string
	if *once != "" {
		marker = filepath.Join(*dataDir, ".restored-"+filepath.Base(filepath.Clean(*once)))
		if _, err := os.Stat(marker); err == nil {
			_, err := fmt.Fprintf(stdout, "restore %q already done; skipping\n", *once)
			return err
		}
	}
	if _, err := os.Stat(*dbPath); err == nil && !*force {
		return fmt.Errorf("restore: %s exists; pass -force to replace it (it is moved aside)", *dbPath)
	}
	aside, err := backup.Restore(ctx, dir, *dbPath, filepath.Join(*dataDir, "salt"), time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "restored %s into %s\n", dir, *dbPath)
	for _, a := range aside {
		fmt.Fprintf(stdout, "  kept %s\n", a)
	}
	if marker != "" {
		if err := os.WriteFile(marker, []byte(dir+"\n"), 0o600); err != nil {
			return err
		}
	}
	if os.Getenv("SWARMWATCH_SALT_FILE") != "" {
		fmt.Fprintln(stdout, "  note: serve reads the salt from SWARMWATCH_SALT_FILE; it must hold the backup's salt (serve refuses a mismatch)")
	}
	return nil
}
