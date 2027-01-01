package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Codex reads telemetry settings from the [otel] table of
// ~/.codex/config.toml, not from the environment. Shape verified against
// Codex CLI 0.145.0 (testdata/otlp/codex-0.145.0-*.jsonl).

// codexOTel returns the [otel] keys that point Codex at swarmwatch's
// OTLP/HTTP endpoint. log_user_prompt stays false (DESIGN.md §11).
func codexOTel(httpEndpoint string) [][2]string {
	ep := strings.TrimRight(httpEndpoint, "/")
	exp := func(path string) string {
		return fmt.Sprintf(`{ otlp-http = { endpoint = %q, protocol = "binary" } }`, ep+path)
	}
	return [][2]string{
		{"exporter", exp("/v1/logs")},
		{"trace_exporter", exp("/v1/traces")},
		{"metrics_exporter", exp("/v1/metrics")},
		{"log_user_prompt", "false"},
	}
}

func codexBlock(httpEndpoint string) string {
	var b strings.Builder
	b.WriteString("[otel]\n")
	for _, kv := range codexOTel(httpEndpoint) {
		fmt.Fprintf(&b, "%s = %s\n", kv[0], kv[1])
	}
	return b.String()
}

var (
	tomlHeader = regexp.MustCompile(`^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*(#.*)?$`)
	tomlKey    = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+|"[^"]*")\s*=`)
)

// mergeCodexConfig merges swarmwatch's [otel] keys into an existing Codex
// config.toml without duplicating the table: keys it sets are replaced in
// place, missing ones are added at the end of the existing [otel] table,
// and a new table is appended only when there is none. Everything else is
// left byte for byte. Configs that spell otel as dotted keys or sub-tables
// are not rewritten (an error asks for a manual edit), because a second
// definition would make the file invalid TOML.
func mergeCodexConfig(existing, httpEndpoint string) (string, error) {
	want := codexOTel(httpEndpoint)
	lines := strings.SplitAfter(existing, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	table := "" // current table name; "" = root
	start, end := -1, -1
	for i, ln := range lines {
		if m := tomlHeader.FindStringSubmatch(strings.TrimRight(ln, "\r\n")); m != nil {
			name := strings.TrimSpace(m[1])
			if strings.HasPrefix(name, "otel.") {
				return "", fmt.Errorf("config has an [%s] sub-table; edit its [otel] settings by hand:\n%s", name, codexBlock(httpEndpoint))
			}
			if table == "otel" && end < 0 {
				end = i
			}
			table = name
			if name == "otel" {
				if start >= 0 {
					return "", errors.New("config defines [otel] twice")
				}
				start = i
			}
			continue
		}
		if m := tomlKey.FindStringSubmatch(ln); m != nil && table == "" && strings.HasPrefix(m[1], "otel.") {
			return "", fmt.Errorf("config sets dotted %s keys; edit its [otel] settings by hand:\n%s", m[1], codexBlock(httpEndpoint))
		}
	}
	if start < 0 {
		out := existing
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		if out != "" {
			out += "\n"
		}
		return out + codexBlock(httpEndpoint), nil
	}
	if end < 0 {
		end = len(lines)
	}
	set := map[string]bool{}
	body := append([]string(nil), lines[start+1:end]...)
	for i, ln := range body {
		m := tomlKey.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		for _, kv := range want {
			if m[1] == kv[0] {
				body[i] = fmt.Sprintf("%s = %s\n", kv[0], kv[1])
				set[kv[0]] = true
			}
		}
	}
	// Insert missing keys after the table's last non-blank line.
	at := len(body)
	for at > 0 && strings.TrimSpace(body[at-1]) == "" {
		at--
	}
	if at > 0 && !strings.HasSuffix(body[at-1], "\n") {
		body[at-1] += "\n"
	}
	var add []string
	for _, kv := range want {
		if !set[kv[0]] {
			add = append(add, fmt.Sprintf("%s = %s\n", kv[0], kv[1]))
		}
	}
	body = append(body[:at], append(add, body[at:]...)...)
	out := append(append(append([]string(nil), lines[:start+1]...), body...), lines[end:]...)
	return strings.Join(out, ""), nil
}
