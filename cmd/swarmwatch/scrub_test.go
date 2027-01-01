package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// swarmwatch scrub -vacuum cleans a database an older version wrote and
// leaves no trace of the removed values in the file.
func TestScrubCommandCleansAndVacuums(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "salt"), []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "swarmwatch.db")
	st, err := sqlite.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "cmdscrubsentinel"
	t0 := time.Unix(1_700_000_000, 0)
	if _, err := st.WriteBatch(ctx, model.Batch{Spans: []model.Span{{TraceID: "t", SpanID: "s", Name: "execute_tool Bash",
		Kind: model.KindExecuteTool, Runtime: model.RuntimeClaudeCode, SessionID: "s", Start: t0, End: t0,
		Attributes: map[string]string{"tool_name": "Bash", "command": "cat /srv/" + secret, "stdout": secret}}}}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	var out, errb bytes.Buffer
	if code := runWith([]string{"scrub", "-data-dir", dir, "-vacuum"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "scrubbed: 1 spans") || !strings.Contains(out.String(), "vacuumed") {
		t.Errorf("output %q", out.String())
	}
	for _, p := range []string{db, db + "-wal"} {
		b, _ := os.ReadFile(p)
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("%s still contains the removed value", filepath.Base(p))
		}
	}
}
