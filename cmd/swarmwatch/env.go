package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// runtimeEnv returns the environment that points a runtime at swarmwatch.
// Content capture flags are never set (DESIGN.md §11).
func runtimeEnv(runtime, grpcEndpoint, httpEndpoint string) (map[string]string, error) {
	switch runtime {
	case "claude-code":
		return map[string]string{
			"CLAUDE_CODE_ENABLE_TELEMETRY":        "1",
			"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1", // traces: exact subagent trees
			"OTEL_METRICS_EXPORTER":               "otlp",
			"OTEL_LOGS_EXPORTER":                  "otlp",
			"OTEL_TRACES_EXPORTER":                "otlp",
			"OTEL_EXPORTER_OTLP_PROTOCOL":         "grpc",
			"OTEL_EXPORTER_OTLP_ENDPOINT":         grpcEndpoint,
			"OTEL_METRIC_EXPORT_INTERVAL":         "10000",
			"OTEL_LOGS_EXPORT_INTERVAL":           "5000",
		}, nil
	case "copilot-cli":
		return map[string]string{
			"COPILOT_OTEL_ENABLED":        "true",
			"OTEL_EXPORTER_OTLP_ENDPOINT": httpEndpoint,
			"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		}, nil
	case "gemini-cli":
		// Gemini CLI logs prompts by default; turn that off explicitly.
		return map[string]string{
			"GEMINI_TELEMETRY_ENABLED":       "true",
			"GEMINI_TELEMETRY_TARGET":        "local",
			"GEMINI_TELEMETRY_OTLP_ENDPOINT": grpcEndpoint,
			"GEMINI_TELEMETRY_OTLP_PROTOCOL": "grpc",
			"GEMINI_TELEMETRY_LOG_PROMPTS":   "false",
		}, nil
	case "codex":
		return nil, nil // config file, not environment: see runEnv
	case "agy":
		return nil, nil // no OpenTelemetry: swarmwatch wrap reads its output (wrap_agy.go)
	}
	return nil, fmt.Errorf("unknown runtime %q (known: %s)", runtime, strings.Join(envRuntimes, ", "))
}

// envRuntimes are the runtimes 'swarmwatch env' knows.
var envRuntimes = []string{"claude-code", "copilot-cli", "codex", "gemini-cli", "agy"}

type envOpts struct {
	grpc, http, codexConfig, hostName string
	write                             bool
}

func (o *envOpts) flags() *flag.FlagSet {
	fs := newFlagSet("env")
	fs.StringVar(&o.grpc, "grpc", "http://127.0.0.1:4317", "swarmwatch OTLP/gRPC endpoint (claude-code, gemini-cli)")
	fs.StringVar(&o.http, "http", "http://127.0.0.1:4318", "swarmwatch OTLP/HTTP endpoint (copilot-cli, codex, agy)")
	fs.StringVar(&o.codexConfig, "codex-config", "", "codex: print this config.toml with swarmwatch's [otel] settings merged in")
	fs.BoolVar(&o.write, "write", false, "codex: write the merged config back to -codex-config (keeps a .bak copy)")
	fs.StringVar(&o.hostName, "host-name", os.Getenv(envHostName), hostNameUsage)
	return fs
}

func runEnv(_ context.Context, args []string, stdout io.Writer) error {
	var o envOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if subHelpRequested(stdout, "env", fs.Args()) {
		return flag.ErrHelp
	}
	if fs.NArg() != 1 {
		return usagef("env", "want one runtime: %s", strings.Join(envRuntimes, ", "))
	}
	grpcEP, httpEP, codexConfig, write := &o.grpc, &o.http, &o.codexConfig, &o.write
	attrs := mergeHostAttrs(os.Getenv(envResourceAttrs), friendlyHost(o.hostName))
	if fs.Arg(0) == "codex" {
		return codexEnv(stdout, *httpEP, *codexConfig, *write, attrs)
	}
	if fs.Arg(0) == "agy" {
		_, err := io.WriteString(stdout, agyEnvNote(*httpEP))
		return err
	}
	env, err := runtimeEnv(fs.Arg(0), *grpcEP, *httpEP)
	if err != nil {
		return usageError{cmd: "env", err: err}
	}
	if attrs != "" {
		env[envResourceAttrs] = attrs
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(stdout, "export %s=%s\n", k, shellQuote(env[k]))
	}
	return nil
}

// agyEnvNote is what 'swarmwatch env agy' prints: comments only, so
// eval "$(swarmwatch env agy)" is harmless.
func agyEnvNote(httpEP string) string {
	flag := ""
	if httpEP != "http://127.0.0.1:4318" {
		flag = " -http " + shellQuote(httpEP)
	}
	return "# Antigravity CLI (agy) has no OpenTelemetry settings: nothing to export.\n" +
		"# Run it through swarmwatch wrap, which reads agy's --output-format stream-json\n" +
		"# and sends the run, turns, model calls (tokens) and tool steps to swarmwatch:\n" +
		"#   swarmwatch wrap" + flag + " -- agy -p \"...\"\n" +
		"# Print mode (-p) only: agy reports nothing about interactive sessions.\n" +
		"# More: swarmwatch help agents\n"
}

const shellSafe = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:,=+@%"

// shellQuote quotes s for a POSIX shell: plain words stay as they are,
// anything else is single-quoted.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, shellSafe) == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// codexEnv prints the [otel] table for Codex, or merges it into an
// existing config file.
func codexEnv(stdout io.Writer, httpEP, path string, write bool, attrs string) error {
	if path == "" {
		if write {
			return usagef("env", "-write needs -codex-config")
		}
		fmt.Fprintln(stdout, "# Codex reads telemetry from ~/.codex/config.toml. Merge this into its [otel] table")
		fmt.Fprintln(stdout, "# (or run: swarmwatch env -codex-config ~/.codex/config.toml -write codex).")
		if attrs != "" {
			fmt.Fprint(stdout, codexHostNote(attrs))
		}
		_, err := io.WriteString(stdout, codexBlock(httpEP))
		return err
	}
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	merged, err := mergeCodexConfig(string(old), httpEP)
	if err != nil {
		return err
	}
	if !write {
		_, err = io.WriteString(stdout, merged)
		return err
	}
	if len(old) > 0 {
		if err := os.WriteFile(path+".bak", old, 0o600); err != nil {
			return err
		}
	}
	if err := os.WriteFile(path, []byte(merged), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "updated %s\n", path)
	if attrs != "" {
		fmt.Fprint(stdout, codexHostNote(attrs))
	}
	return nil
}

// codexHostNote is the host-name advice for Codex: config.toml has no
// resource-attribute key, so the name travels in the environment
// (swarmwatch wrap -runtime codex sets it for you).
func codexHostNote(attrs string) string {
	return "# Host name: config.toml has no key for it; Codex reads it from the environment\n" +
		"# (swarmwatch wrap -runtime codex -- codex sets it for you):\n" +
		"#   export " + envResourceAttrs + "=" + shellQuote(attrs) + "\n"
}
