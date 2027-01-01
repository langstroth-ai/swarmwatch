package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
)

// The CLI documents itself so that a person or a coding agent can run
// swarmwatch from the binary alone:
//
//	swarmwatch help                      commands and topics
//	swarmwatch help <command> [sub]      purpose, usage, every flag with its default,
//	swarmwatch <command> -h | --help     environment, examples, exit codes
//	swarmwatch help <topic>              guides (embedded from help/*.txt)
//	swarmwatch help all                  everything above, in one page
//
// help_test.go keeps it complete: every command, flag, subcommand and topic
// must render, and every flag a topic mentions must exist.

//go:embed help/*.txt
var topicFiles embed.FS

type envVar struct{ name, desc string }

type exitCodeDoc struct {
	code    string
	meaning string
}

type subcommand struct {
	name, usage, summary, detail string
}

// cmdHelp is a command's manual page. The flags come from its FlagSet.
type cmdHelp struct {
	usage       []string // usage lines, starting with "swarmwatch <name>"
	description string
	subs        []subcommand
	subsTitle   string // "Subcommands" unless set
	env         []envVar
	examples    []string // shell lines; "# ..." lines are comments
	exits       []exitCodeDoc
}

// standardExits are the codes every command shares.
var standardExits = []exitCodeDoc{
	{"0", "success (also -h/--help)"},
	{"1", "error; the message on stderr says what failed"},
	{"2", "usage error: unknown flag, missing or bad argument"},
}

type topic struct{ name, summary string }

// topics lists the guides in display order; each has help/<name>.txt
// except "environment" and "all", which are generated.
var topics = []topic{
	{"quickstart", "run it on this machine and see an agent's runs in five commands"},
	{"deploy", "one-shot install, verify and teardown: laptop, home-lab hub (systemd), Docker, Kubernetes"},
	{"agents", "what Claude Code, Codex, Copilot CLI, Gemini CLI, agy, gateways and Ligus send; host names"},
	{"connect", "setup patterns: one shot, persistent without secrets, remote hubs, Kubernetes, verifying, troubleshooting"},
	{"auth", "the four -auth-mode values, roles, token files, sessions; ingest vs API tokens"},
	{"backup", "backups, restore, scheduled backups and the salt"},
	{"troubleshooting", "ports in use, 401s, refused binds, salt mismatch, full disk, no runs"},
	{"environment", "every environment variable swarmwatch reads, by command"},
	{"all", "every command's help and every topic, in one page"},
}

func topicText(name string) (string, bool) {
	switch name {
	case "environment":
		var b strings.Builder
		writeEnvironmentTopic(&b)
		return b.String(), true
	case "all":
		var b strings.Builder
		writeAll(&b)
		return b.String(), true
	}
	for _, t := range topics {
		if t.name == name {
			body, err := topicFiles.ReadFile("help/" + name + ".txt")
			if err != nil {
				return "", false
			}
			return string(body), true
		}
	}
	return "", false
}

func writeTopHelp(w io.Writer) {
	fmt.Fprint(w, `swarmwatch: observability for agent swarms. One binary: OTLP receiver,
run-tree assembler, cost ledger, SQLite store, JSON API and web UI.

Usage:
  swarmwatch <command> [flags] [args]
  swarmwatch help [<command> [<subcommand>] | <topic>]

Commands:
`)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, c := range commands() {
		fmt.Fprintf(tw, "  %s\t%s\n", c.name, c.summary)
	}
	tw.Flush()
	fmt.Fprint(w, "\nHelp topics (swarmwatch help <topic>):\n")
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, t := range topics {
		fmt.Fprintf(tw, "  %s\t%s\n", t.name, t.summary)
	}
	tw.Flush()
	fmt.Fprint(w, `
Every command takes -h or --help. Flags take one or two dashes (-json and
--json are the same); flags go before positional arguments.

New here: swarmwatch help quickstart. Deploying (also for coding agents):
swarmwatch help deploy. Check a running server: swarmwatch verify --json.

Exit codes:
  0  success
  1  error, or a failed check (status, verify)
  2  usage error (unknown command or flag, bad argument)
  wrap exits with the wrapped command's own status.
`)
}

// writeCommandHelp prints a command's manual page.
func writeCommandHelp(w io.Writer, name string) {
	c, ok := findCommand(name)
	if !ok {
		return
	}
	h := helpFor(name)
	fmt.Fprintf(w, "swarmwatch %s: %s\n\nUsage:\n", c.name, c.summary)
	for _, u := range h.usage {
		fmt.Fprintf(w, "  %s\n", u)
	}
	if h.description != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimRight(h.description, "\n"))
	}
	if len(h.subs) > 0 {
		title := h.subsTitle
		if title == "" {
			title = "Subcommands"
		}
		fmt.Fprintf(w, "\n%s (swarmwatch help %s <name> for details):\n", title, c.name)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, s := range h.subs {
			fmt.Fprintf(tw, "  %s\t%s\n", s.name, s.summary)
		}
		tw.Flush()
	}
	fmt.Fprint(w, "\nFlags:\n")
	fs := c.flags()
	n := 0
	fs.VisitAll(func(*flag.Flag) { n++ })
	if n == 0 {
		fmt.Fprint(w, "  none\n")
	} else {
		hideSecretDefaults(fs)
		fs.SetOutput(w)
		fs.PrintDefaults()
		fs.SetOutput(io.Discard)
	}
	fmt.Fprint(w, "\nEnvironment:\n")
	if len(h.env) == 0 {
		fmt.Fprint(w, "  none\n")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, e := range h.env {
			fmt.Fprintf(tw, "  %s\t%s\n", e.name, e.desc)
		}
		tw.Flush()
	}
	fmt.Fprint(w, "\nExamples:\n")
	for _, e := range h.examples {
		fmt.Fprintf(w, "  %s\n", e)
	}
	writeExits(w, h.exits)
}

// secretFlags take their default from a secret environment variable: help
// must never print the value (an agent reading -h would log it).
var secretFlags = map[string]bool{"token": true, "api-token": true}

func hideSecretDefaults(fs *flag.FlagSet) {
	fs.VisitAll(func(f *flag.Flag) {
		if secretFlags[f.Name] && f.DefValue != "" {
			f.DefValue = ""
			f.Usage += " [currently set from the environment; value hidden]"
		}
	})
}

func writeExits(w io.Writer, exits []exitCodeDoc) {
	if exits == nil {
		exits = standardExits
	}
	fmt.Fprint(w, "\nExit codes:\n")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, e := range exits {
		fmt.Fprintf(tw, "  %s\t%s\n", e.code, e.meaning)
	}
	tw.Flush()
}

func findSub(cmd, name string) (subcommand, bool) {
	for _, s := range helpFor(cmd).subs {
		if s.name == name {
			return s, true
		}
	}
	return subcommand{}, false
}

func writeSubHelp(w io.Writer, cmd string, s subcommand) {
	fmt.Fprintf(w, "swarmwatch %s %s: %s\n\nUsage:\n  %s\n", cmd, s.name, s.summary, s.usage)
	if s.detail != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimRight(s.detail, "\n"))
	}
	fmt.Fprintf(w, "\nFlags: as for '%s' (swarmwatch help %s).\n", cmd, cmd)
	writeExits(w, helpFor(cmd).exits)
}

// subHelpRequested prints a subcommand's help when args (the positional
// arguments after the command's flags) are "<sub> ... -h|--help".
func subHelpRequested(w io.Writer, cmd string, args []string) bool {
	if len(args) < 2 {
		return false
	}
	s, ok := findSub(cmd, args[0])
	if !ok {
		return false
	}
	for _, a := range args[1:] {
		if a == "-h" || a == "-help" || a == "--help" {
			writeSubHelp(w, cmd, s)
			return true
		}
	}
	return false
}

func runHelp(_ context.Context, args []string, stdout io.Writer) error {
	fs := newFlagSet("help")
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	switch fs.NArg() {
	case 0:
		writeTopHelp(stdout)
		return nil
	case 1, 2:
	default:
		return usagef("help", "want at most a command and a subcommand")
	}
	name := fs.Arg(0)
	if _, ok := findCommand(name); ok {
		if fs.NArg() == 2 {
			s, ok := findSub(name, fs.Arg(1))
			if !ok {
				return usagef("help", "%s has no subcommand %q", name, fs.Arg(1))
			}
			writeSubHelp(stdout, name, s)
			return nil
		}
		writeCommandHelp(stdout, name)
		return nil
	}
	if text, ok := topicText(name); ok && fs.NArg() == 1 {
		_, err := io.WriteString(stdout, text)
		return err
	}
	names := make([]string, 0, len(topics))
	for _, t := range topics {
		names = append(names, t.name)
	}
	return usagef("help", "no command or topic %q (topics: %s)", name, strings.Join(names, ", "))
}

func writeEnvironmentTopic(w io.Writer) {
	fmt.Fprint(w, `ENVIRONMENT VARIABLES

Every variable swarmwatch reads, and the commands that read it. A flag
given on the command line wins over its variable. Secrets (tokens) are
better passed as files (-token-file, -auth-tokens-dir) or through a
systemd EnvironmentFile than on a command line.

`)
	byVar := map[string][]string{}
	desc := map[string]string{}
	for _, c := range commands() {
		for _, e := range helpFor(c.name).env {
			byVar[e.name] = append(byVar[e.name], c.name)
			if _, ok := desc[e.name]; !ok {
				desc[e.name] = e.desc
			}
		}
	}
	names := make([]string, 0, len(byVar))
	for n := range byVar {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "%s\n    %s\n    read by: %s\n", n, desc[n], strings.Join(byVar[n], ", "))
	}
}

func writeAll(w io.Writer) {
	writeTopHelp(w)
	for _, c := range commands() {
		fmt.Fprintf(w, "\n%s\n\n", strings.Repeat("=", 72))
		writeCommandHelp(w, c.name)
		for _, s := range helpFor(c.name).subs {
			fmt.Fprintf(w, "\n%s\n\n", strings.Repeat("-", 72))
			writeSubHelp(w, c.name, s)
		}
	}
	for _, t := range topics {
		if t.name == "all" {
			continue
		}
		text, _ := topicText(t.name)
		fmt.Fprintf(w, "\n%s\n\n%s", strings.Repeat("=", 72), text)
	}
}
