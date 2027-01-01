package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func runCLI(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var o, e bytes.Buffer
	code = runWith(args, &o, &e)
	return o.String(), e.String(), code
}

// Every command's help, however asked for, exits 0 and documents the
// usage line, every registered flag, the environment, examples and exit
// codes.
func TestEveryCommandHasCompleteHelp(t *testing.T) {
	for _, c := range commands() {
		h := helpFor(c.name)
		if len(h.usage) == 0 || len(h.examples) == 0 {
			t.Errorf("%s: helpFor has no usage or no examples", c.name)
			continue
		}
		var pages []string
		for _, args := range [][]string{{c.name, "-h"}, {c.name, "--help"}, {"help", c.name}} {
			out, errOut, code := runCLI(t, args...)
			if code != 0 || errOut != "" {
				t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
			}
			pages = append(pages, out)
		}
		if pages[0] != pages[1] || pages[0] != pages[2] {
			t.Errorf("%s: -h, --help and help %s differ", c.name, c.name)
		}
		page := pages[0]
		for _, u := range h.usage {
			if !strings.HasPrefix(u, "swarmwatch ") || !strings.Contains(page, "  "+u+"\n") {
				t.Errorf("%s: usage line %q missing or malformed", c.name, u)
			}
		}
		for _, want := range []string{"Usage:", "Flags:", "Environment:", "Examples:", "Exit codes:", "\n  0", "\n  2"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: help lacks %q", c.name, want)
			}
		}
		c.flags().VisitAll(func(f *flag.Flag) {
			if !regexp.MustCompile(`(?m)^  -` + regexp.QuoteMeta(f.Name) + `\b`).MatchString(page) {
				t.Errorf("%s: help does not document flag -%s", c.name, f.Name)
			}
			// Every variable a flag defaults from is listed under Environment.
			for _, m := range regexp.MustCompile(`env (SWARMWATCH_[A-Z_]+)`).FindAllStringSubmatch(f.Usage, -1) {
				if !hasEnv(h, m[1]) {
					t.Errorf("%s: flag -%s reads %s but the Environment section omits it", c.name, f.Name, m[1])
				}
			}
		})
		for _, s := range h.subs {
			out, _, code := runCLI(t, "help", c.name, s.name)
			if code != 0 || !strings.Contains(out, s.usage) || !strings.Contains(out, "Exit codes:") {
				t.Errorf("help %s %s: exit %d, page %q", c.name, s.name, code, out)
			}
			if !strings.Contains(page, "  "+s.name) {
				t.Errorf("%s: help does not list subcommand %s", c.name, s.name)
			}
		}
	}
}

func hasEnv(h cmdHelp, name string) bool {
	for _, e := range h.env {
		if e.name == name {
			return true
		}
	}
	return false
}

// Every SWARMWATCH_ variable the command sources read is documented on
// some command's page (and so in 'help environment').
func TestEveryEnvVarIsDocumented(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`Getenv\("(SWARMWATCH_[A-Z_]+)"\)`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			found := false
			for _, c := range commands() {
				found = found || hasEnv(helpFor(c.name), m[1])
			}
			if !found {
				t.Errorf("%s reads %s, which no command's help documents", f, m[1])
			}
		}
	}
	out, _, _ := runCLI(t, "help", "environment")
	if !strings.Contains(out, "SWARMWATCH_INGEST_TOKEN") || !strings.Contains(out, "read by: serve, verify") {
		t.Errorf("help environment: %s", out)
	}
}

func TestTopLevelHelpAndTopics(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		out, _, code := runCLI(t, args...)
		if code != 0 {
			t.Fatalf("%v: exit %d", args, code)
		}
		for _, c := range commands() {
			if !regexp.MustCompile(`(?m)^  ` + c.name + ` +\S`).MatchString(out) {
				t.Errorf("%v: command %s not listed", args, c.name)
			}
		}
		for _, tp := range topics {
			if !regexp.MustCompile(`(?m)^  ` + tp.name + ` +\S`).MatchString(out) {
				t.Errorf("%v: topic %s not listed", args, tp.name)
			}
		}
		if !strings.Contains(out, "Exit codes:") {
			t.Errorf("%v: no exit codes", args)
		}
	}
	for _, tp := range topics {
		out, _, code := runCLI(t, "help", tp.name)
		if code != 0 || len(strings.TrimSpace(out)) < 200 {
			t.Errorf("help %s: exit %d, %d bytes", tp.name, code, len(out))
		}
	}
	// No args: usage on stderr, exit 2.
	if out, errOut, code := runCLI(t); code != 2 || out != "" || !strings.Contains(errOut, "Commands:") {
		t.Errorf("no args: exit %d", code)
	}
}

func TestUsageErrorsExit2(t *testing.T) {
	for _, args := range [][]string{
		{"nope"}, {"serve", "-no-such-flag"}, {"serve", "extra"}, {"backup"}, {"restore"},
		{"env"}, {"env", "nope"}, {"wrap"}, {"replay"}, {"scrape"}, {"alerts"}, {"alerts", "bogus"},
		{"calibrate", "nope"}, {"status", "-json=maybe"}, {"verify", "x"}, {"version", "x"},
		{"help", "nope"}, {"help", "alerts", "nope"}, {"scrape", "-profile", "nope", "http://x"},
	} {
		_, errOut, code := runCLI(t, args...)
		if code != 2 {
			t.Errorf("%v: exit %d, want 2 (stderr %q)", args, code, errOut)
		}
		if args[0] != "nope" && !strings.Contains(errOut, "swarmwatch help") {
			t.Errorf("%v: stderr lacks the help pointer: %q", args, errOut)
		}
	}
}

// Help never prints a secret that a flag defaults from.
func TestHelpHidesSecretDefaults(t *testing.T) {
	t.Setenv("SWARMWATCH_INGEST_TOKEN", "s3cret-ingest-token-value")
	t.Setenv("SWARMWATCH_API_TOKEN", "s3cret-api-token-value")
	out, _, _ := runCLI(t, "serve", "-h")
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "value hidden") {
		t.Fatalf("serve -h leaks or does not mark a secret default:\n%s", out)
	}
}

// Flags the guides mention must exist, so the docs cannot drift from the
// binary. Flags of other tools (kubectl, helm, docker, ...) are skipped by
// segment: the words after such a tool up to the next |, ;, &&, $( or (.
func TestTopicFlagsExist(t *testing.T) {
	known := map[string]bool{"h": true, "help": true, "version": true}
	for _, c := range commands() {
		c.flags().VisitAll(func(f *flag.Flag) { known[f.Name] = true })
	}
	foreign := map[string]bool{}
	for _, w := range strings.Fields(`kubectl helm docker curl openssl base64 systemctl launchctl useradd install
		sh bash mkdir chmod chgrp chown rm test cat printf tee cut sed grep env lsof ss df journalctl id tr kill
		ssh claude copilot gemini codex agy ligus rsync rclone restic go make tailscale umask open seq sleep echo
		touch ls ps for while if then do done mktemp export sudo`) {
		foreign[w] = true
	}
	texts := map[string]string{}
	for _, tp := range topics {
		if tp.name != "all" && tp.name != "environment" {
			texts["topic "+tp.name], _ = topicText(tp.name)
		}
	}
	for _, c := range commands() {
		h := helpFor(c.name)
		s := h.description + "\n" + strings.Join(h.examples, "\n") + "\n" + strings.Join(h.usage, "\n")
		for _, sub := range h.subs {
			s += "\n" + sub.usage + "\n" + sub.detail
		}
		texts["command "+c.name] = s
	}
	splitter := regexp.MustCompile(`\|\||&&|\$\(|[|;(\x60&]`)
	flagRE := regexp.MustCompile(`^--?([a-z][a-z0-9-]*)`)
	for where, text := range texts {
		checking := true // false after another tool's name, until "swarmwatch"
		for _, line := range strings.Split(text, "\n") {
			cont := checking
			for i, seg := range splitter.Split(line, -1) {
				checking = true
				if i == 0 && strings.HasPrefix(strings.TrimSpace(seg), "-") {
					checking = cont // a continued command line (previous line ended in \)
				}
				afterDashDash := false
				words := strings.Fields(seg)
				for j, w := range words {
					word := strings.Trim(w, `'"#.,:`)
					switch {
					case word == "swarmwatch" && j+1 < len(words) && isCommand(words[j+1]):
						checking, afterDashDash = true, false
					case foreign[word] || strings.HasPrefix(word, "hack/") || strings.HasPrefix(word, "./"):
						checking = false
					case w == "--" && checking:
						afterDashDash = true // the wrapped command's own flags follow
					}
					if !checking || afterDashDash {
						continue
					}
					for _, part := range strings.Split(strings.Trim(w, `'"([,`), "/") {
						if m := flagRE.FindStringSubmatch(part); m != nil && !known[m[1]] {
							t.Errorf("%s mentions -%s, which no command has: %q", where, m[1], strings.TrimSpace(line))
						}
					}
				}
			}
			if !strings.HasSuffix(strings.TrimSpace(line), "\\") {
				checking = true
			}
		}
	}
}

func isCommand(name string) bool {
	_, ok := findCommand(strings.Trim(name, `'"`))
	return ok
}

func TestVersionJSON(t *testing.T) {
	out, _, code := runCLI(t, "version", "--json")
	var v map[string]string
	if code != 0 || json.Unmarshal([]byte(out), &v) != nil || v["name"] != "swarmwatch" || v["version"] != version {
		t.Fatalf("version --json: exit %d, %q", code, out)
	}
	if out, _, code := runCLI(t, "--version"); code != 0 || !strings.HasPrefix(out, "swarmwatch ") {
		t.Fatalf("--version: exit %d, %q", code, out)
	}
}

// startServe runs serve in-process on free loopback ports and returns its
// API and OTLP/HTTP base URLs.
func startServe(t *testing.T, extra ...string) (api, otlp string) {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	out := &lockedBuffer{}
	errc := make(chan error, 1)
	args := append([]string{"-data-dir", dir, "-listen", "127.0.0.1:0", "-otlp-grpc", "", "-otlp-http", "127.0.0.1:0",
		"-assemble-debounce", "0", "-alert-interval", "0", "-claims-interval", "0"}, extra...)
	go func() { errc <- runServe(ctx, args, out) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-errc:
		case <-time.After(30 * time.Second):
			t.Error("serve did not stop")
		}
	})
	re := regexp.MustCompile(`ui/api  (http://\S+)[\s\S]*otlp    (http://\S+)`)
	for i := 0; i < 400; i++ {
		if m := re.FindStringSubmatch(out.String()); m != nil {
			return m[1], m[2]
		}
		select {
		case err := <-errc:
			t.Fatalf("serve exited: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatalf("serve did not start: %q", out.String())
	return "", ""
}

func decodeReport(t *testing.T, out string) checkReport {
	t.Helper()
	var r checkReport
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("not the stable JSON schema: %v\n%s", err, out)
	}
	for _, c := range r.Checks {
		if c.Name == "" || c.Detail == "" || (!c.OK && c.Fix == "") {
			t.Errorf("incomplete check %+v", c)
		}
	}
	return r
}

func checkNames(r checkReport) map[string]bool {
	m := map[string]bool{}
	for _, c := range r.Checks {
		m[c.Name] = c.OK
	}
	return m
}

func TestStatusAndVerifyJSON(t *testing.T) {
	t.Setenv("SWARMWATCH_API_TOKEN", "")
	t.Setenv("SWARMWATCH_INGEST_TOKEN", "")
	t.Setenv("SWARMWATCH_INGEST_TOKEN_FILE", "")
	api, otlp := startServe(t)

	out, errOut, code := runCLI(t, "verify", "-url", api, "-otlp-http", otlp, "-wait", "10s", "--json")
	r := decodeReport(t, out)
	if code != 0 || !r.OK {
		t.Fatalf("verify: exit %d, %s %s", code, out, errOut)
	}
	names := checkNames(r)
	for _, n := range []string{"api.healthz", "api.readyz", "auth", "runs", "otlp.auth", "otlp.ingest", "run.visible"} {
		if ok, seen := names[n]; !seen || !ok {
			t.Errorf("verify: check %s missing or failed: %s", n, out)
		}
	}

	out, _, code = runCLI(t, "status", "-url", api, "-json")
	r = decodeReport(t, out)
	if code != 0 || !r.OK || !strings.Contains(out, "1 root runs") || !strings.Contains(out, "auth mode none") {
		t.Fatalf("status: exit %d, %s", code, out)
	}
	if out, _, code := runCLI(t, "status", "-url", api); code != 0 || !strings.Contains(out, "PASS  api.healthz") || !strings.HasSuffix(out, "ok\n") {
		t.Fatalf("status text: exit %d, %s", code, out)
	}

	// Nothing listening: ok false, exit 1, still valid JSON.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	for _, cmd := range []string{"status", "verify"} {
		out, _, code := runCLI(t, cmd, "-url", dead.URL, "--json")
		if r := decodeReport(t, out); code != 1 || r.OK || len(r.Checks) == 0 || r.Checks[0].Fix == "" {
			t.Errorf("%s against nothing: exit %d, %s", cmd, code, out)
		}
	}
}

// With an ingest token, verify proves ingest is fail-closed and needs the
// same token to send its span.
func TestVerifyIngestToken(t *testing.T) {
	t.Setenv("SWARMWATCH_API_TOKEN", "")
	t.Setenv("SWARMWATCH_INGEST_TOKEN", "")
	t.Setenv("SWARMWATCH_INGEST_TOKEN_FILE", "")
	tok := "verify-test-ingest-token-0123456789"
	api, otlp := startServe(t, "-token", tok)

	out, _, code := runCLI(t, "verify", "-url", api, "-otlp-http", otlp, "--json")
	r := decodeReport(t, out)
	if names := checkNames(r); code != 1 || r.OK || !names["otlp.auth"] || names["otlp.ingest"] {
		t.Fatalf("verify without the token: exit %d, %s", code, out)
	}
	if !strings.Contains(out, "SWARMWATCH_INGEST_TOKEN") {
		t.Errorf("the fix should name the variable: %s", out)
	}

	out, _, code = runCLI(t, "verify", "-url", api, "-otlp-http", otlp, "-skip-ingest", "--json")
	if r := decodeReport(t, out); code != 0 || !r.OK || checkNames(r)["otlp.ingest"] {
		t.Fatalf("verify -skip-ingest: exit %d, %s", code, out)
	}

	f := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(f, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SWARMWATCH_INGEST_TOKEN_FILE", f)
	out, _, code = runCLI(t, "verify", "-url", api, "-otlp-http", otlp, "--json")
	if r := decodeReport(t, out); code != 0 || !r.OK {
		t.Fatalf("verify with the token file: exit %d, %s", code, out)
	}
}

// In token mode without credentials, status passes (login required) and
// does not count runs; a wrong token fails.
func TestStatusTokenMode(t *testing.T) {
	t.Setenv("SWARMWATCH_API_TOKEN", "")
	dir := t.TempDir()
	tok := strings.Repeat("a1", 20)
	if err := os.WriteFile(filepath.Join(dir, "me"), []byte("viewer:"+tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	api, _ := startServe(t, "-auth-mode", "token", "-auth-tokens-dir", dir)

	out, _, code := runCLI(t, "status", "-url", api, "--json")
	r := decodeReport(t, out)
	if names := checkNames(r); code != 0 || !r.OK || !names["auth"] {
		t.Fatalf("status, no token: exit %d, %s", code, out)
	} else if _, counted := names["runs"]; counted {
		t.Fatalf("runs counted without credentials: %s", out)
	}
	t.Setenv("SWARMWATCH_API_TOKEN", tok)
	out, _, code = runCLI(t, "status", "-url", api, "--json")
	if r := decodeReport(t, out); code != 0 || !r.OK || !strings.Contains(out, "role viewer") || !strings.Contains(out, "0 root runs") {
		t.Fatalf("status, viewer token: exit %d, %s", code, out)
	}
	t.Setenv("SWARMWATCH_API_TOKEN", strings.Repeat("b2", 20))
	if out, _, code := runCLI(t, "status", "-url", api, "--json"); code != 1 {
		t.Fatalf("status, wrong token: exit %d, %s", code, out)
	}
}
