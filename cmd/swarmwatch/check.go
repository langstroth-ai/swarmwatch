package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// The status and verify commands talk to a running server and report a
// list of checks, as text or as one JSON object (--json) with a stable
// schema that scripts and coding agents can rely on:
//
//	{"ok": bool, "checks": [{"name": str, "ok": bool, "detail": str, "fix": str}]}
//
// ok is true when every check passed; fix says what to do next when a check
// failed (and may hint at something optional when it passed). Exit 0 when
// ok, 1 when a check failed, 2 on a usage error.

type checkResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
}

type checkReport struct {
	OK     bool          `json:"ok"`
	Checks []checkResult `json:"checks"`
}

func newCheckReport() *checkReport { return &checkReport{OK: true, Checks: []checkResult{}} }

func (r *checkReport) add(name string, ok bool, detail, fix string) {
	r.Checks = append(r.Checks, checkResult{Name: name, OK: ok, Detail: detail, Fix: fix})
	r.OK = r.OK && ok
}

// finish prints the report and returns the command's result: nil, or an
// exitError(1) when a check failed.
func (r *checkReport) finish(w io.Writer, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			return err
		}
	} else {
		for _, c := range r.Checks {
			st := "PASS"
			if !c.OK {
				st = "FAIL"
			}
			fmt.Fprintf(w, "%-4s  %-14s %s\n", st, c.Name, c.Detail)
			if c.Fix != "" {
				fmt.Fprintf(w, "      %-14s fix: %s\n", "", c.Fix)
			}
		}
		if r.OK {
			fmt.Fprintln(w, "ok")
		} else {
			fmt.Fprintln(w, "FAILED")
		}
	}
	if !r.OK {
		return exitError{code: codeError}
	}
	return nil
}

// apiClient makes the small HTTP calls status and verify need.
type apiClient struct {
	http  *http.Client
	token string // Authorization: Bearer, when set
}

// do sends one request and decodes a JSON body into v (when v is non-nil and the
// status is 200). It returns the status code, or an error when the server
// could not be reached.
func (c *apiClient) do(ctx context.Context, method, url, token string, body io.Reader, v any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if v != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, v); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: bad JSON: %w", method, url, err)
		}
	}
	return resp.StatusCode, nil
}

func (c *apiClient) get(ctx context.Context, url string, v any) (int, error) {
	return c.do(ctx, http.MethodGet, url, c.token, nil, v)
}

// noRedirects makes a client return a redirect as the response instead of
// following it: these clients send bearer tokens (API, ingest), and a
// redirect must not carry them to another host or turn a POST into a GET
// that reports success.
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// newHTTPClient returns a client that also trusts the PEM certificates in
// caFile (a private CA or a self-signed hub certificate), when given.
func newHTTPClient(timeout time.Duration, caFile string) (*http.Client, error) {
	c := &http.Client{Timeout: timeout, CheckRedirect: noRedirects}
	if caFile == "" {
		return c, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, usagef("", "-ca-file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("-ca-file %s: no PEM certificates", caFile)
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	c.Transport = t
	return c, nil
}

func defaultAPIURL() string {
	if u := os.Getenv("SWARMWATCH_URL"); u != "" {
		return u
	}
	return "http://127.0.0.1:7317"
}

// healthChecks adds api.healthz and api.readyz and returns the version the
// server reports (empty when it hides it from unauthenticated callers).
// With wait > 0 it first retries until the server answers ready or wait
// has passed (for scripts that just started serve).
func healthChecks(ctx context.Context, c *apiClient, base string, wait time.Duration, r *checkReport) (reachable bool, ver string) {
	for deadline := time.Now().Add(wait); wait > 0 && time.Now().Before(deadline); {
		if code, err := c.get(ctx, base+"/api/v1/readyz", nil); err == nil && code == http.StatusOK {
			break
		}
		select {
		case <-ctx.Done():
			return false, ""
		case <-time.After(500 * time.Millisecond):
		}
	}
	var h struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	code, err := c.get(ctx, base+"/api/v1/healthz", &h)
	switch {
	case err != nil && code == 0:
		r.add("api.healthz", false, "cannot reach "+base+": "+err.Error(),
			"start it (swarmwatch serve), or pass -url with the address serve prints as ui/api (see: swarmwatch help troubleshooting)")
		return false, ""
	case code != http.StatusOK:
		r.add("api.healthz", false, "GET /api/v1/healthz returned "+strconv.Itoa(code), "read serve's log (stderr)")
	default:
		d := "GET /api/v1/healthz 200"
		if h.Version != "" {
			d += ", version " + h.Version
		}
		r.add("api.healthz", true, d, "")
	}
	code, err = c.get(ctx, base+"/api/v1/readyz", nil)
	if err != nil || code != http.StatusOK {
		r.add("api.readyz", false, fmt.Sprintf("GET /api/v1/readyz returned %d", code),
			"serve is starting or shutting down; retry in a few seconds, else read its log")
	} else {
		r.add("api.readyz", true, "GET /api/v1/readyz 200", "")
	}
	return true, h.Version
}

// --- status ---

type statusOpts struct {
	url, caFile   string
	timeout, wait time.Duration
	json          bool
}

func (o *statusOpts) flags() *flag.FlagSet {
	fs := newFlagSet("status")
	fs.StringVar(&o.url, "url", defaultAPIURL(), "swarmwatch API base URL (env SWARMWATCH_URL)")
	fs.DurationVar(&o.timeout, "timeout", 5*time.Second, "timeout for each request")
	fs.DurationVar(&o.wait, "wait", 0, "first wait up to this long for the server to answer ready (e.g. 30s right after starting it)")
	fs.StringVar(&o.caFile, "ca-file", "", "also trust the PEM certificates in this file for https URLs (a private CA or self-signed certificate)")
	fs.BoolVar(&o.json, "json", false, `print one JSON object: {"ok","checks":[{"name","ok","detail","fix"}]}`)
	return fs
}

func runStatus(ctx context.Context, args []string, stdout io.Writer) error {
	var o statusOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("status", "unexpected argument %q", fs.Arg(0))
	}
	base := strings.TrimRight(o.url, "/")
	hc, err := newHTTPClient(o.timeout, o.caFile)
	if err != nil {
		return withCmd(err, "status")
	}
	c := &apiClient{http: hc, token: os.Getenv("SWARMWATCH_API_TOKEN")}
	r := newCheckReport()
	if ok, _ := healthChecks(ctx, c, base, o.wait, r); ok {
		authAndRuns(ctx, c, base, r)
	}
	return r.finish(stdout, o.json)
}

// authAndRuns adds the auth check (mode and role from whoami) and, when
// reads are allowed, the run count. It reports whether reads work.
func authAndRuns(ctx context.Context, c *apiClient, base string, r *checkReport) bool {
	var who struct {
		Mode  string `json:"mode"`
		Role  string `json:"role"`
		Actor string `json:"actor"`
	}
	code, err := c.get(ctx, base+"/api/v1/auth/whoami", &who)
	switch {
	case err != nil:
		r.add("auth", false, "GET /api/v1/auth/whoami: "+err.Error(), "read serve's log")
		return false
	case code == http.StatusUnauthorized && c.token == "":
		r.add("auth", true, "login required (auth mode token, oidc or proxy); no credentials given, so runs are not counted",
			"set SWARMWATCH_API_TOKEN to a viewer token to read runs (see: swarmwatch help auth)")
		return false
	case code == http.StatusUnauthorized:
		r.add("auth", false, "SWARMWATCH_API_TOKEN was refused (401)",
			"use a token from serve's -auth-tokens-dir (file content <role>:<token>; send only the part after the colon)")
		return false
	case code != http.StatusOK:
		r.add("auth", false, fmt.Sprintf("GET /api/v1/auth/whoami returned %d", code), "read serve's log")
		return false
	case who.Mode == "none":
		r.add("auth", true, "auth mode none (no login; reads open to whoever reaches the port)", "")
	default:
		r.add("auth", true, fmt.Sprintf("auth mode %s, signed in with role %s", who.Mode, who.Role), "")
	}
	var runs struct {
		Runs []json.RawMessage `json:"runs"`
	}
	const limit = 1000
	code, err = c.get(ctx, base+"/api/v1/runs?roots=1&limit="+strconv.Itoa(limit), &runs)
	switch {
	case err != nil:
		r.add("runs", false, "GET /api/v1/runs: "+err.Error(), "read serve's log")
		return false
	case code != http.StatusOK:
		r.add("runs", false, fmt.Sprintf("GET /api/v1/runs returned %d", code),
			"403: the token's role cannot read; use a viewer, editor or admin token")
		return false
	}
	n := strconv.Itoa(len(runs.Runs))
	if len(runs.Runs) >= limit {
		n = "at least " + n
	}
	fix := ""
	if len(runs.Runs) == 0 {
		fix = "no agent has sent telemetry yet: point one at the OTLP receiver (see: swarmwatch help agents)"
	}
	r.add("runs", true, n+" root runs", fix)
	return true
}

// --- verify ---

type verifyOpts struct {
	url, otlpHTTP, caFile string
	timeout, wait         time.Duration
	skipIngest            bool
	json                  bool
}

func (o *verifyOpts) flags() *flag.FlagSet {
	fs := newFlagSet("verify")
	fs.StringVar(&o.url, "url", defaultAPIURL(), "swarmwatch API base URL (env SWARMWATCH_URL)")
	fs.StringVar(&o.otlpHTTP, "otlp-http", "http://127.0.0.1:4318", "swarmwatch OTLP/HTTP endpoint (serve -otlp-http; https when serve has -otlp-tls-cert)")
	fs.DurationVar(&o.timeout, "timeout", 20*time.Second, "how long to wait for the synthetic span to show up as a run")
	fs.DurationVar(&o.wait, "wait", 0, "first wait up to this long for the server to answer ready (e.g. 30s right after starting it)")
	fs.StringVar(&o.caFile, "ca-file", "", "also trust the PEM certificates in this file for https URLs (a private CA or self-signed certificate)")
	fs.BoolVar(&o.skipIngest, "skip-ingest", false, "check health, auth and that OTLP refuses requests without a token, but send no span (when no ingest token is at hand, e.g. through a port-forward after helm test)")
	fs.BoolVar(&o.json, "json", false, `print one JSON object: {"ok","checks":[{"name","ok","detail","fix"}]}`)
	return fs
}

// ingestToken returns the OTLP bearer token verify sends: the same
// variables serve reads (SWARMWATCH_INGEST_TOKEN, else the file named by
// SWARMWATCH_INGEST_TOKEN_FILE).
func ingestToken() (string, error) {
	if t := os.Getenv("SWARMWATCH_INGEST_TOKEN"); t != "" {
		return t, nil
	}
	if f := os.Getenv("SWARMWATCH_INGEST_TOKEN_FILE"); f != "" {
		return readTokenFile(f)
	}
	return "", nil
}

// verifySpan is one synthetic invoke_agent span: a run with agent name
// swarmwatch-verify, found again by its session (conversation) id.
func verifySpan(traceID, session string, now time.Time) string {
	ns := strconv.FormatInt(now.UnixNano(), 10)
	return `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"swarmwatch-verify"}}]},` +
		`"scopeSpans":[{"scope":{"name":"swarmwatch-verify"},"spans":[{"traceId":"` + traceID + `","spanId":"0102030405060708",` +
		`"name":"invoke_agent swarmwatch-verify","kind":1,"startTimeUnixNano":"` + ns + `","endTimeUnixNano":"` + ns + `",` +
		`"attributes":[{"key":"gen_ai.conversation.id","value":{"stringValue":"` + session + `"}},` +
		`{"key":"gen_ai.operation.name","value":{"stringValue":"invoke_agent"}},` +
		`{"key":"gen_ai.agent.name","value":{"stringValue":"swarmwatch-verify"}}]}]}]}]}`
}

func runVerify(ctx context.Context, args []string, stdout io.Writer) error {
	var o verifyOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("verify", "unexpected argument %q", fs.Arg(0))
	}
	tok, err := ingestToken()
	if err != nil {
		return fmt.Errorf("ingest token: %w", err)
	}
	base := strings.TrimRight(o.url, "/")
	otlp := strings.TrimRight(o.otlpHTTP, "/") + "/v1/traces"
	hc, err := newHTTPClient(10*time.Second, o.caFile)
	if err != nil {
		return withCmd(err, "verify")
	}
	c := &apiClient{http: hc, token: os.Getenv("SWARMWATCH_API_TOKEN")}
	r := newCheckReport()
	reachable, _ := healthChecks(ctx, c, base, o.wait, r)
	if !reachable {
		return r.finish(stdout, o.json)
	}
	canRead := authAndRuns(ctx, c, base, r)

	// Fail closed: an export without a token must be refused whenever a
	// token is in use (and always with -skip-ingest, which is for exposed
	// deployments that are reached through a port-forward).
	code, err := c.do(ctx, http.MethodPost, otlp, "", strings.NewReader(`{"resourceSpans":[]}`), nil)
	switch {
	case err != nil && code == 0:
		r.add("otlp.reachable", false, "cannot reach "+o.otlpHTTP+": "+err.Error(),
			"pass -otlp-http with serve's OTLP/HTTP address (serve prints it as otlp); https:// when serve has -otlp-tls-cert")
		return r.finish(stdout, o.json)
	case code == http.StatusUnauthorized:
		r.add("otlp.auth", true, "OTLP/HTTP without a token refused (401)", "")
	case code == http.StatusOK && (tok != "" || o.skipIngest):
		r.add("otlp.auth", false, "OTLP/HTTP accepted a request without a token",
			"serve needs -token, -token-file or -tokens-dir; -otlp-no-auth is only for an authenticating proxy in front")
	case code == http.StatusOK:
		r.add("otlp.auth", true, "OTLP/HTTP accepts requests without a token (fine on loopback; serve refuses this on a network address unless -otlp-no-auth)", "")
	default:
		r.add("otlp.auth", false, fmt.Sprintf("OTLP/HTTP returned %d", code), otlpFix(code))
	}
	if o.skipIngest {
		return r.finish(stdout, o.json)
	}

	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	traceID := hex.EncodeToString(b)
	session := "swarmwatch-verify-" + traceID
	code, err = c.do(ctx, http.MethodPost, otlp, tok, strings.NewReader(verifySpan(traceID, session, time.Now())), nil)
	switch {
	case err != nil:
		r.add("otlp.ingest", false, "POST "+otlp+": "+err.Error(), "read serve's log")
	case code == http.StatusOK:
		r.add("otlp.ingest", true, "synthetic span accepted (200)", "")
	case code == http.StatusUnauthorized:
		r.add("otlp.ingest", false, "synthetic span refused (401)",
			"set SWARMWATCH_INGEST_TOKEN (or SWARMWATCH_INGEST_TOKEN_FILE) to the token serve takes with -token/-token-file, or one from -tokens-dir")
	default:
		r.add("otlp.ingest", false, fmt.Sprintf("synthetic span got %d", code), otlpFix(code))
	}
	if code != http.StatusOK {
		return r.finish(stdout, o.json)
	}
	if !canRead {
		r.add("run.visible", false, "cannot read runs back without API credentials",
			"set SWARMWATCH_API_TOKEN to a viewer token, or run with -skip-ingest")
		return r.finish(stdout, o.json)
	}
	deadline := time.Now().Add(o.timeout)
	for {
		var runs struct {
			Runs []struct {
				ID        string `json:"id"`
				SessionID string `json:"session_id"`
				AgentName string `json:"agent_name"`
			} `json:"runs"`
		}
		if code, err := c.get(ctx, base+"/api/v1/runs?limit=200", &runs); err == nil && code == http.StatusOK {
			for _, run := range runs.Runs {
				if run.SessionID == session || strings.Contains(run.ID, traceID) {
					r.add("run.visible", true, "the span became run "+run.ID+" (agent swarmwatch-verify)", "")
					return r.finish(stdout, o.json)
				}
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	r.add("run.visible", false, fmt.Sprintf("no run for the synthetic span after %s", o.timeout),
		"assembly may be slow (serve -assemble-debounce) or failing: read serve's log; retry with a longer -timeout")
	return r.finish(stdout, o.json)
}

// withCmd names the command in a usage error built before it was known.
func withCmd(err error, cmd string) error {
	var ue usageError
	if errors.As(err, &ue) {
		ue.cmd = cmd
		return ue
	}
	return err
}

func otlpFix(code int) string {
	switch code {
	case http.StatusServiceUnavailable:
		return "serve refuses ingest retryably: low disk on the data volume (-min-free-disk) or overload (-otlp-max-inflight); see: swarmwatch help troubleshooting"
	case http.StatusRequestEntityTooLarge:
		return "request over -otlp-max-body"
	case http.StatusNotFound:
		return "-otlp-http must point at serve's OTLP/HTTP receiver (default port 4318), not the API"
	}
	return "read serve's log"
}

// --- version ---

type versionOpts struct{ json bool }

func (o *versionOpts) flags() *flag.FlagSet {
	fs := newFlagSet("version")
	fs.BoolVar(&o.json, "json", false, `print {"name","version","go","os","arch"} as JSON`)
	return fs
}

func runVersion(_ context.Context, args []string, stdout io.Writer) error {
	var o versionOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("version", "unexpected argument %q", fs.Arg(0))
	}
	if o.json {
		return json.NewEncoder(stdout).Encode(map[string]string{"name": "swarmwatch", "version": version,
			"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH})
	}
	_, err := fmt.Fprintln(stdout, "swarmwatch", version)
	return err
}
