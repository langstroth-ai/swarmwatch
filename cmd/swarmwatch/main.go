// Command swarmwatch is the single swarmwatch binary: OTLP receiver, scraper,
// run-graph assembler, store, API and UI.
//
// Every command documents itself (swarmwatch help <command>, or -h/--help),
// and the guides people and coding agents need to run it without the web
// docs are embedded too (swarmwatch help <topic>); see help.go.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// Exit codes shared by every command (documented in each command's help).
const (
	codeOK    = 0
	codeError = 1
	codeUsage = 2
)

type command struct {
	name    string
	summary string
	// flags builds the command's flag set (unbound to a run): help and the
	// help test enumerate it, so every flag is documented.
	flags func() *flag.FlagSet
	run   func(ctx context.Context, args []string, stdout io.Writer) error
}

func commands() []command {
	return []command{
		{"serve", "run the receiver, store, assembler, API and UI", func() *flag.FlagSet { return new(serveOpts).flags() }, runServe},
		{"status", "report a running server's health, auth mode and run count", func() *flag.FlagSet { return new(statusOpts).flags() }, runStatus},
		{"verify", "check a running server end to end (health, OTLP ingest, read back)", func() *flag.FlagSet { return new(verifyOpts).flags() }, runVerify},
		{"backup", "write a backup (database snapshot + salt) of a data directory", func() *flag.FlagSet { return new(backupOpts).flags() }, runBackup},
		{"restore", "restore a backup into a data directory (serve stopped)", func() *flag.FlagSet { return new(restoreOpts).flags() }, runRestore},
		{"scrub", "re-apply the privacy allowlist to a database's existing rows, then optionally VACUUM (serve stopped)", func() *flag.FlagSet { return new(scrubOpts).flags() }, runScrub},
		{"env", "print the environment that points an agent runtime at swarmwatch", func() *flag.FlagSet { return new(envOpts).flags() }, runEnv},
		{"wrap", "run an agent CLI with telemetry on and run ids linking it to its launcher", func() *flag.FlagSet { return new(wrapOpts).flags() }, runWrap},
		{"statusline", "Claude Code status-line forwarder: plan windows to swarmwatch", func() *flag.FlagSet { return new(statuslineOpts).flags() }, runStatusline},
		{"record", "capture raw OTLP into a fixture file (JSON Lines)", func() *flag.FlagSet { return new(recordOpts).flags() }, runRecord},
		{"demo", "serve built-in synthetic demo data from its own data directory", func() *flag.FlagSet { return new(demoOpts).flags() }, runDemo},
		{"replay", "replay a fixture file into a database", func() *flag.FlagSet { return new(replayOpts).flags() }, runReplay},
		{"scrape", "scrape a Prometheus endpoint once and print the samples", func() *flag.FlagSet { return new(scrapeOpts).flags() }, runScrape},
		{"ligus", "read Ligus's content-free facts export into the store", func() *flag.FlagSet { return new(ligusOpts).flags() }, runLigus},
		{"alerts", "print the built-in alert rules or a Prometheus rule file", func() *flag.FlagSet { return new(alertsOpts).flags() }, runAlerts},
		{"calibrate", "import offline calibration data (source=offline)", func() *flag.FlagSet { return new(calibrateOpts).flags() }, runCalibrate},
		{"version", "print the version", func() *flag.FlagSet { return new(versionOpts).flags() }, runVersion},
		{"help", "show help for a command or a topic", func() *flag.FlagSet { return newFlagSet("help") }, runHelp},
	}
}

func findCommand(name string) (command, bool) {
	for _, c := range commands() {
		if c.name == name {
			return c, true
		}
	}
	return command{}, false
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	return runWith(args, os.Stdout, os.Stderr)
}

func runWith(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		writeTopHelp(stderr)
		return codeUsage
	}
	name := args[0]
	switch name {
	case "-h", "-help", "--help":
		writeTopHelp(stdout)
		return codeOK
	case "-version", "--version":
		name = "version"
	}
	c, ok := findCommand(name)
	if !ok {
		fmt.Fprintf(stderr, "swarmwatch: unknown command %q\n\n", name)
		writeTopHelp(stderr)
		return codeUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return exitCode(c.run(ctx, args[1:], stdout), stderr)
}

// exitCode maps a command's error to the process exit status and reports
// it on stderr: 0 ok (and help), 2 usage, the code an exitError carries
// (wrap's child, a failed status/verify check), else 1.
func exitCode(err error, stderr io.Writer) int {
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return codeOK
	}
	var ee exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintln(stderr, "swarmwatch:", ue.err)
		for _, u := range helpFor(ue.cmd).usage {
			fmt.Fprintln(stderr, "usage: "+u)
		}
		fmt.Fprintf(stderr, "Run 'swarmwatch help %s' for flags, examples and exit codes.\n", ue.cmd)
		return codeUsage
	}
	fmt.Fprintln(stderr, "swarmwatch:", err)
	return codeError
}

// usageError is a bad command line: exit 2 with the usage line.
type usageError struct {
	cmd string
	err error
}

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func usagef(cmd, format string, a ...any) error {
	return usageError{cmd: cmd, err: fmt.Errorf(format, a...)}
}

// exitError carries an exit code to main without a message: the wrapped
// command's own status (wrap), or 1 for failed checks (status, verify),
// which have already reported what failed.
type exitError struct{ code int }

func (e exitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

// newFlagSet returns a flag set that reports nothing itself: parseFlags
// prints help (-h) to stdout and turns parse errors into usage errors.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	return fs
}

// parseFlags parses args; -h/--help prints the command's help to stdout
// and returns flag.ErrHelp (exit 0); a bad flag is a usage error (exit 2).
func parseFlags(fs *flag.FlagSet, args []string, stdout io.Writer) error {
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		writeCommandHelp(stdout, fs.Name())
		return flag.ErrHelp
	}
	if err != nil {
		return usageError{cmd: fs.Name(), err: err}
	}
	return nil
}
