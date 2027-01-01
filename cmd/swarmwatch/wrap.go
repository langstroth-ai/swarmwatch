package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// wrapFlushEvery is how often wrap sends the spans it builds (agy) while
// the command runs.
const wrapFlushEvery = 2 * time.Second

// wrapStdout is where wrap writes a command's output it reads itself (agy).
var wrapStdout io.Writer = os.Stdout

// Environment variables `swarmwatch wrap` reads and sets (DESIGN.md §6.4).
const (
	envRunID         = "SWARMWATCH_RUN_ID"        // this wrapped process's run id; inherited by its children
	envTraceparent   = "TRACEPARENT"              // W3C trace context, passed through untouched
	envResourceAttrs = "OTEL_RESOURCE_ATTRIBUTES" // where the run ids are stamped
	attrRunID        = "swarmwatch.run.id"        // = rungraph.AttrRunID
	attrRunParentID  = "swarmwatch.run.parent_id" // = rungraph.AttrRunParentID
	attrRuntimeName  = "swarmwatch.runtime.name"  // for runtimes without their own service.name
	wrapExitCodeMask = 0xff
)

// runtimeFor guesses the runtime from the wrapped command's name.
func runtimeFor(argv0 string) string {
	switch strings.TrimSuffix(filepath.Base(argv0), ".exe") {
	case "claude":
		return "claude-code"
	case "copilot", "gh-copilot":
		return "copilot-cli"
	case "agy":
		return "agy"
	}
	return ""
}

// wrapChildKeeps are the SWARMWATCH_* variables a wrapped process gets:
// what a nested wrap or statusline needs to find the server and name the
// host. Every other SWARMWATCH_* variable (API and ingest tokens, token
// files and directories, server settings) is withheld from the agent, as
// the Ligus exporter withholds them from the Ligus CLI. A nested wrap
// authenticates with the OTEL_EXPORTER_OTLP_HEADERS the agent uses.
var wrapChildKeeps = map[string]bool{envRunID: true, envHostName: true, "SWARMWATCH_URL": true}

// wrapEnv builds the child's environment: the parent's minus swarmwatch's
// secrets and settings (wrapChildKeeps), plus the runtime's
// telemetry settings (unless already set), plus run ids. A wrapped process
// launched from inside another wrapped process (SWARMWATCH_RUN_ID set)
// stamps that run as its parent; the run-graph cross-session pass turns it
// into a spawn edge. TRACEPARENT is inherited as-is, giving an exact trace
// edge when the runtime honours it.
func wrapEnv(parent []string, runtime, runID, grpcEP, httpEP, host string) ([]string, error) {
	env := map[string]string{}
	var order []string
	for _, kv := range parent {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(k), "SWARMWATCH_") && !wrapChildKeeps[k] {
			continue
		}
		if _, dup := env[k]; !dup {
			order = append(order, k)
		}
		env[k] = v
	}
	set := func(k, v string) {
		if _, ok := env[k]; !ok {
			order = append(order, k)
		}
		env[k] = v
	}
	if runtime != "" {
		rt, err := runtimeEnv(runtime, grpcEP, httpEP)
		if err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(rt))
		for k := range rt {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := env[k]; !ok {
				set(k, rt[k])
			}
		}
	}
	parentRun := env[envRunID]
	// Resource attributes: drop run ids inherited from an outer wrap, then
	// stamp ours.
	var attrs []string
	for _, kv := range strings.Split(env[envResourceAttrs], ",") {
		k, _, _ := strings.Cut(strings.TrimSpace(kv), "=")
		if kv == "" || k == attrRunID || k == attrRunParentID {
			continue
		}
		attrs = append(attrs, strings.TrimSpace(kv))
	}
	attrs = append(attrs, attrRunID+"="+runID)
	if parentRun != "" && parentRun != runID {
		attrs = append(attrs, attrRunParentID+"="+parentRun)
	}
	if runtime == "" {
		attrs = append(attrs, attrRuntimeName+"=wrapped")
	}
	set(envResourceAttrs, mergeHostAttrs(strings.Join(attrs, ","), host))
	set(envRunID, runID)
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+env[k])
	}
	return out, nil
}

func newRunID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "wrap_" + hex.EncodeToString(b), nil
}

type wrapOpts struct {
	runtime, grpc, http, hostName string
	printEnv                      bool
}

func (o *wrapOpts) flags() *flag.FlagSet {
	fs := newFlagSet("wrap")
	fs.StringVar(&o.runtime, "runtime", "auto", "runtime of the wrapped command (claude-code, copilot-cli, gemini-cli, codex, agy, none; auto guesses claude-code, copilot-cli or agy from its name)")
	fs.StringVar(&o.grpc, "grpc", "http://127.0.0.1:4317", "swarmwatch OTLP/gRPC endpoint")
	fs.StringVar(&o.http, "http", "http://127.0.0.1:4318", "swarmwatch OTLP/HTTP endpoint (also where wrap sends the exit record, and agy's spans)")
	fs.BoolVar(&o.printEnv, "print-env", false, "print the environment changes instead of running the command")
	fs.StringVar(&o.hostName, "host-name", os.Getenv(envHostName), hostNameUsage)
	return fs
}

func runWrap(ctx context.Context, args []string, stdout io.Writer) error {
	var o wrapOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	argv := fs.Args()
	if len(argv) == 0 {
		return usagef("wrap", "no command to run")
	}
	runtime, grpcEP, httpEP, printEnv := &o.runtime, &o.grpc, &o.http, &o.printEnv
	rt := *runtime
	switch rt {
	case "auto":
		rt = runtimeFor(argv[0])
	case "none":
		rt = ""
	}
	runID, err := newRunID()
	if err != nil {
		return err
	}
	env, err := wrapEnv(os.Environ(), rt, runID, *grpcEP, *httpEP, friendlyHost(o.hostName))
	if err != nil {
		return err
	}
	if *printEnv {
		before := map[string]string{}
		for _, kv := range os.Environ() {
			k, v, _ := strings.Cut(kv, "=")
			before[k] = v
		}
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			if before[k] != v {
				fmt.Fprintf(stdout, "export %s=%s\n", k, shellQuote(v))
			}
		}
		return nil
	}

	// agy has no OpenTelemetry: wrap reads its stream-json output instead
	// (wrap_agy.go).
	agyMode, agyModel := agyAsIs, ""
	if rt == "agy" {
		var args []string
		agyMode, args, agyModel = agyPlan(argv[1:])
		argv = append([]string{argv[0]}, args...)
	}
	exp := newWrapExporter(*httpEP, env, wrapStderr)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var agyOut io.ReadCloser
	var tracker *agyTracker
	if agyMode != agyAsIs {
		cmd.Stdout = nil
		if agyOut, err = cmd.StdoutPipe(); err != nil {
			return fmt.Errorf("wrap: %w", err)
		}
		tracker = newAgyTracker(agyModel, resourceAttrs(env))
	}
	// The child gets terminal signals itself (same process group); forward
	// the ones sent to us alone, and don't let ctx cancellation kill it
	// before it can shut down cleanly.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("wrap: %w", err)
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sigs:
				_ = cmd.Process.Signal(s)
			case <-done:
				return
			}
		}
	}()
	if tracker != nil {
		stopFlush := make(chan struct{})
		flushed := make(chan struct{})
		go func() { // spans of long turns show up while they run
			defer close(flushed)
			tick := time.NewTicker(wrapFlushEvery)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					exp.traces(ctx, tracker.take())
				case <-stopFlush:
					return
				}
			}
		}()
		if cerr := agyCopy(agyOut, wrapStdout, agyMode, tracker, time.Now); cerr != nil {
			fmt.Fprintf(wrapStderr, "swarmwatch wrap: reading agy output: %v\n", cerr)
			_, _ = io.Copy(wrapStdout, agyOut)
		}
		close(stopFlush)
		<-flushed
	}
	err = cmd.Wait()
	close(done)
	ended := time.Now()
	if x, ok := exitOf(err); ok {
		if tracker != nil {
			tracker.finish(x, ended)
			exp.traces(ctx, tracker.take())
		}
		exp.logs(ctx, exitLogs(runID, os.Getenv(envRunID), firstNonEmptyStr(rt, "none"), started, ended, x))
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitError{code: ee.ExitCode() & wrapExitCodeMask}
	}
	return err
}
