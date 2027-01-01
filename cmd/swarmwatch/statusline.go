package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
)

// statusLineInput is the subset of Claude Code's status-line JSON we read.
type statusLineInput struct {
	SessionID string `json:"session_id"`
	Model     struct {
		DisplayName string `json:"display_name"`
	} `json:"model"`
	RateLimits map[string]*struct {
		UsedPercentage *float64 `json:"used_percentage"`
		ResetsAt       int64    `json:"resets_at"`
	} `json:"rate_limits"`
}

func runStatusline(ctx context.Context, args []string, stdout io.Writer) error {
	return statusline(ctx, args, os.Stdin, stdout, os.Stderr, &http.Client{CheckRedirect: noRedirects})
}

type statuslineOpts struct {
	url, account, exec string
	timeout            time.Duration
	verbose            bool
}

func (o *statuslineOpts) flags() *flag.FlagSet {
	fs := newFlagSet("statusline")
	def := os.Getenv("SWARMWATCH_URL")
	if def == "" {
		def = "http://127.0.0.1:7317"
	}
	fs.StringVar(&o.url, "url", def, "swarmwatch API base URL (env SWARMWATCH_URL)")
	fs.StringVar(&o.account, "account", "", "billing account (label or ba_ id); default: resolved from the session's telemetry")
	fs.StringVar(&o.exec, "exec", "", "run this status-line command with the same stdin and print its output instead of the default line")
	fs.DurationVar(&o.timeout, "timeout", 400*time.Millisecond, "timeout for the forward")
	fs.BoolVar(&o.verbose, "v", false, "report forwarding errors on stderr")
	return fs
}

func statusline(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, client *http.Client) error {
	var o statuslineOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("statusline", "unexpected argument %q", fs.Arg(0))
	}
	base, account, execCmd, timeout, verbose := &o.url, &o.account, &o.exec, &o.timeout, &o.verbose
	raw, _ := io.ReadAll(io.LimitReader(stdin, 1<<20))
	var in statusLineInput
	_ = json.Unmarshal(raw, &in)

	post := statuslinePost(in, *account)
	if len(post.Windows) > 0 {
		if err := forward(ctx, client, strings.TrimRight(*base, "/")+"/api/v1/plan-windows", post, *timeout); err != nil && *verbose {
			fmt.Fprintln(stderr, "swarmwatch statusline:", err)
		}
	}

	if *execCmd != "" {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", *execCmd)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(raw), stdout, stderr
		if err := cmd.Run(); err != nil && *verbose {
			fmt.Fprintln(stderr, "swarmwatch statusline: exec:", err)
		}
		return nil
	}
	fmt.Fprintln(stdout, defaultStatusLine(in, post))
	return nil
}

// statuslinePost keeps only the session id and the rate-limit windows.
func statuslinePost(in statusLineInput, account string) api.PlanWindowPost {
	p := api.PlanWindowPost{Runtime: "claude-code", SessionID: in.SessionID, Account: account}
	names := make([]string, 0, len(in.RateLimits))
	for k := range in.RateLimits {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		w := in.RateLimits[name]
		if w == nil || w.UsedPercentage == nil {
			continue
		}
		p.Windows = append(p.Windows, api.PlanWindowReport{Window: name, UsedPercentage: *w.UsedPercentage, ResetsAt: w.ResetsAt})
	}
	return p
}

func forward(ctx context.Context, client *http.Client, url string, p api.PlanWindowPost, timeout time.Duration) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := os.Getenv("SWARMWATCH_API_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s: %s", url, resp.Status)
	}
	return nil
}

var windowShort = map[string]string{"five_hour": "5h", "seven_day": "7d", "spend_limit": "spend"}

func defaultStatusLine(in statusLineInput, p api.PlanWindowPost) string {
	parts := []string{}
	if in.Model.DisplayName != "" {
		parts = append(parts, in.Model.DisplayName)
	}
	for _, w := range p.Windows {
		n := windowShort[w.Window]
		if n == "" {
			n = w.Window
		}
		parts = append(parts, fmt.Sprintf("%s %.0f%%", n, w.UsedPercentage))
	}
	if len(parts) == 0 {
		return "swarmwatch"
	}
	return strings.Join(parts, " · ")
}
