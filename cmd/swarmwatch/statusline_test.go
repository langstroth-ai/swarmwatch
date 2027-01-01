package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Claude Code's status-line JSON (documented shape), with paths that must
// never be forwarded.
const statusIn = `{
  "session_id": "sess-1",
  "transcript_path": "/private/path/transcript.jsonl",
  "cwd": "/private/path/repo",
  "model": {"id": "claude-opus-5-5", "display_name": "Opus"},
  "workspace": {"current_dir": "/private/path/repo", "project_dir": "/private/path/repo"},
  "cost": {"total_cost_usd": 1.25},
  "rate_limits": {
    "five_hour": {"used_percentage": 23.5, "resets_at": 1738425600},
    "seven_day": {"used_percentage": 41, "resets_at": 1738857600}
  }
}`

func TestStatuslineForwardsOnlyWindows(t *testing.T) {
	var mu sync.Mutex
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/api/v1/plan-windows" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request %s %s", r.URL.Path, r.Header.Get("Content-Type"))
		}
		got, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"recorded":2}`))
	}))
	defer srv.Close()
	var out, errb bytes.Buffer
	if err := statusline(context.Background(), []string{"-url", srv.URL}, strings.NewReader(statusIn), &out, &errb, srv.Client()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	body := string(got)
	mu.Unlock()
	for _, want := range []string{`"session_id":"sess-1"`, `"window":"five_hour"`, `"used_percentage":23.5`, `"resets_at":1738425600`, `"window":"seven_day"`} {
		if !strings.Contains(body, want) {
			t.Errorf("posted body lacks %s: %s", want, body)
		}
	}
	for _, bad := range []string{"/private", "transcript", "cwd", "total_cost"} {
		if strings.Contains(body, bad) {
			t.Errorf("posted body leaks %q: %s", bad, body)
		}
	}
	if line := strings.TrimSpace(out.String()); line != "Opus · 5h 24% · 7d 41%" {
		t.Errorf("status line %q", line)
	}
}

// The status line never fails: no server, no rate limits, garbage input.
func TestStatuslineNeverFails(t *testing.T) {
	for _, in := range []string{"", "not json", `{"session_id":"x"}`, statusIn} {
		var out bytes.Buffer
		if err := statusline(context.Background(), []string{"-url", "http://127.0.0.1:1"}, strings.NewReader(in), &out, io.Discard, http.DefaultClient); err != nil {
			t.Errorf("%q: %v", in, err)
		}
		if out.Len() == 0 {
			t.Errorf("%q: empty status line", in)
		}
	}
}

func TestStatuslineExecChains(t *testing.T) {
	var out bytes.Buffer
	if err := statusline(context.Background(), []string{"-url", "http://127.0.0.1:1", "-exec", "grep -o sess-1"},
		strings.NewReader(statusIn), &out, io.Discard, http.DefaultClient); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "sess-1" {
		t.Errorf("chained output %q", out.String())
	}
}
