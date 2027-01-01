package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d", url, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}

// The demo loads the embedded data re-anchored to now into its own data
// directory, serves it with every view populated and nothing red, and
// Clear demo stops the server and deletes the demo database.
func TestDemoServesAndClears(t *testing.T) {
	t.Setenv("SWARMWATCH_DATA_DIR", t.TempDir()) // the "real" data dir
	dir := filepath.Join(t.TempDir(), "demo")
	out := &lockedBuffer{}
	errc := make(chan error, 1)
	go func() {
		errc <- runDemo(context.Background(), []string{"-data-dir", dir, "-listen", "127.0.0.1:0"}, out)
	}()
	re := regexp.MustCompile(`ui/api  (http://\S+)`)
	var base string
	for i := 0; i < 800 && base == ""; i++ {
		// Wait for the whole banner: the Next lines follow the addresses.
		if m := re.FindStringSubmatch(out.String()); m != nil && strings.Contains(out.String(), "Next:") {
			base = m[1] + "/api/v1"
		}
		time.Sleep(25 * time.Millisecond)
	}
	if base == "" {
		t.Fatalf("demo did not start: %q", out.String())
	}
	for _, want := range []string{"Demo data: synthetic", "otlp    off"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("startup output lacks %q: %s", want, out.String())
		}
	}

	var setup struct {
		Demo     bool   `json:"demo"`
		OTLPGRPC string `json:"otlp_grpc"`
	}
	getJSON(t, base+"/setup", &setup)
	if !setup.Demo || setup.OTLPGRPC != "" {
		t.Errorf("setup: %+v (want demo, no receivers)", setup)
	}

	var insp struct {
		Status string `json:"status"`
		Tiles  []struct{ Key, Status, Reason string }
	}
	getJSON(t, base+"/inspection?window=24h", &insp)
	if insp.Status == "bad" {
		t.Errorf("a fresh demo's home page is red: %+v", insp.Tiles)
	}
	status := map[string]string{}
	for _, x := range insp.Tiles {
		status[x.Key] = x.Status
	}
	for _, k := range []string{"queenright", "brood", "stores", "space", "swarm", "pests", "entrance"} {
		if status[k] == "unknown" || status[k] == "" {
			t.Errorf("tile %s has no data in the demo: %+v", k, insp.Tiles)
		}
	}

	var roots struct{ Runs []store.RunSummary }
	getJSON(t, base+"/runs?roots=1&limit=200", &roots)
	deepest := 0
	for _, r := range roots.Runs {
		deepest = max(deepest, r.Descendants)
		if r.End.After(time.Now().Add(time.Minute)) {
			t.Errorf("run %s ends in the future: %v", r.ID, r.End)
		}
	}
	if len(roots.Runs) < 10 || deepest < 7 || roots.Runs[0].Start.Before(time.Now().Add(-time.Hour)) {
		t.Errorf("roots: %d, deepest tree %d, newest %v", len(roots.Runs), deepest, roots.Runs[0].Start)
	}

	// Every default window has data: agents (7 d), inference (1 h), cost.
	var agents struct {
		Agents []struct {
			Agent       string  `json:"agent"`
			FailureRate float64 `json:"failure_rate"`
		} `json:"agents"`
	}
	getJSON(t, base+"/agents?window=7d", &agents)
	failing := 0
	for _, a := range agents.Agents {
		if a.FailureRate > 0 {
			failing++
		}
	}
	if len(agents.Agents) < 6 || failing != 1 {
		t.Errorf("agents: %+v", agents.Agents)
	}
	var inf struct {
		Endpoints []struct {
			Endpoint string           `json:"endpoint"`
			Series   []map[string]any `json:"series"`
			Turns    []map[string]any `json:"turns"`
			Profile  string           `json:"profile"`
			Calls    *struct {
				Calls  int `json:"calls"`
				Failed int `json:"failed"`
			} `json:"calls"`
		} `json:"endpoints"`
	}
	getJSON(t, base+"/inference?window=1h", &inf)
	// Two scraped endpoints, plus the rerank worker only the gateway reports.
	if len(inf.Endpoints) != 3 || len(inf.Endpoints[0].Series) < 60 || len(inf.Endpoints[0].Turns) == 0 ||
		inf.Endpoints[0].Calls == nil || inf.Endpoints[0].Calls.Calls == 0 ||
		inf.Endpoints[1].Profile != "gateway" || inf.Endpoints[1].Calls == nil || inf.Endpoints[1].Calls.Failed != 1 {
		t.Errorf("inference: %+v", inf.Endpoints)
	}
	var pw struct {
		Windows []struct {
			Window    string  `json:"window"`
			UsedRatio float64 `json:"used_ratio"`
		} `json:"windows"`
	}
	getJSON(t, base+"/plan-windows", &pw)
	if len(pw.Windows) != 2 || pw.Windows[0].UsedRatio != 0.81 {
		t.Errorf("plan windows: %+v", pw.Windows)
	}
	var rep struct {
		Totals struct {
			ComputeUSD float64 `json:"compute_usd"`
			MeteredUSD float64 `json:"metered_usd"`
			KWh        float64 `json:"kwh"`
		} `json:"totals"`
	}
	getJSON(t, base+"/cost?group_by=billing_model&from="+time.Now().Add(-7*24*time.Hour).UTC().Format(time.RFC3339), &rep)
	if rep.Totals.ComputeUSD <= 0 || rep.Totals.MeteredUSD <= 0 || rep.Totals.KWh <= 0 {
		t.Errorf("cost totals: %+v", rep.Totals)
	}
	var alerts struct {
		Alerts []struct{ Rule, State string } `json:"alerts"`
	}
	getJSON(t, base+"/alerts?resolved=1", &alerts)
	states := map[string]bool{}
	for _, a := range alerts.Alerts {
		states[a.State] = true
	}
	if !states["resolved"] {
		t.Errorf("alerts: %+v", alerts.Alerts)
	}
	var hosts struct {
		Hosts []struct {
			HostID string `json:"host_id"`
			Online bool   `json:"online"`
		} `json:"hosts"`
	}
	getJSON(t, base+"/hosts", &hosts)
	// Two heartbeating hosts, plus the laptop the Claude Code sessions name
	// (host.name, no heartbeats).
	online := map[string]bool{}
	for _, h := range hosts.Hosts {
		online[h.HostID] = h.Online
	}
	if len(hosts.Hosts) != 3 || !online["desk-gpu"] || !online["sff-node"] || online["demo-laptop"] {
		t.Errorf("hosts: %+v", hosts.Hosts)
	}

	resp, err := http.Post(base+"/demo/clear", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("clear: %d", resp.StatusCode)
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("demo exited with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("demo did not stop after Clear demo")
	}
	if _, err := os.Stat(filepath.Join(dir, "swarmwatch.db")); !os.IsNotExist(err) {
		t.Errorf("demo database still there: %v", err)
	}
	if !strings.Contains(out.String(), "Demo cleared") {
		t.Errorf("no cleared message: %s", out.String())
	}
}

// The demo never touches real data: not the real data directory, not a
// database that is not demo data.
func TestDemoRefusesRealData(t *testing.T) {
	real := t.TempDir()
	t.Setenv("SWARMWATCH_DATA_DIR", real)
	if err := checkDemoDir(real); err == nil || !strings.Contains(err.Error(), "real data directory") {
		t.Errorf("real data dir: %v", err)
	}
	other := t.TempDir()
	st, err := sqlite.Open(context.Background(), filepath.Join(other, "swarmwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := checkDemoDir(other); err == nil || !strings.Contains(err.Error(), "not swarmwatch demo data") {
		t.Errorf("non-demo database: %v", err)
	}
	_, _, code := runCLI(t, "demo", "-data-dir", other, "-load-only")
	if code != 1 {
		t.Errorf("demo over a real database: exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(other, "swarmwatch.db")); err != nil {
		t.Errorf("the real database was touched: %v", err)
	}
	// An empty or demo directory is fine, and -load-only reloads it.
	demo := t.TempDir()
	for range 2 {
		out, errOut, code := runCLI(t, "demo", "-data-dir", demo, "-load-only")
		if code != 0 || !strings.Contains(out, "re-anchored to now") {
			t.Fatalf("load-only: %d %q %q", code, out, errOut)
		}
	}
}

// replay -shift-to-now re-anchors recorded fixtures to now, marks a
// database it created as fixture data (kept whole by serve), and says
// where each file went.
func TestReplayShiftToNow(t *testing.T) {
	data := t.TempDir()
	db := filepath.Join(t.TempDir(), "demo.db")
	fx := testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents)
	out, errOut, code := runCLI(t, "replay", "-data-dir", data, "-db", db, "-shift-to-now", fx)
	if code != 0 {
		t.Fatalf("replay: %d %s", code, errOut)
	}
	for _, want := range []string{"database  " + db, "salt      " + filepath.Join(data, "salt"), "shifted ", "Next: swarmwatch serve -data-dir " + data + " -db " + db} {
		if !strings.Contains(out, want) {
			t.Errorf("replay output lacks %q:\n%s", want, out)
		}
	}
	st, err := sqlite.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs, err := st.ListRuns(context.Background(), store.RunFilter{Limit: 100})
	if err != nil || len(runs) == 0 {
		t.Fatalf("runs: %v %v", runs, err)
	}
	newest := time.Time{}
	for _, r := range runs {
		if r.End.After(newest) {
			newest = r.End
		}
	}
	if d := time.Since(newest); d < -time.Minute || d > 10*time.Minute {
		t.Errorf("newest run ended %v ago, want about now", d)
	}
	if ds, _ := st.Meta(context.Background(), sqlite.MetaDataset); ds != sqlite.DatasetFixture {
		t.Errorf("dataset = %q, want fixture", ds)
	}
}

// Replaying into a database that already holds data never marks it as
// fixture data (it would stop retention on a real database).
func TestReplayIntoExistingDataKeepsRetention(t *testing.T) {
	data := t.TempDir()
	db := filepath.Join(t.TempDir(), "real.db")
	fx := testfixtures.OTLP(testfixtures.ClaudeCodeTwoSubagents)
	if _, e, code := runCLI(t, "replay", "-data-dir", data, "-db", db, fx); code != 0 {
		t.Fatal(e)
	}
	st, err := sqlite.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(context.Background(), sqlite.MetaDataset, ""); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, e, code := runCLI(t, "replay", "-data-dir", data, "-db", db, testfixtures.OTLP(testfixtures.ClaudeCodeAPIError)); code != 0 {
		t.Fatal(e)
	}
	st, err = sqlite.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if ds, _ := st.Meta(context.Background(), sqlite.MetaDataset); ds != "" {
		t.Errorf("dataset = %q on a database that held data", ds)
	}
}

func TestServeNextLines(t *testing.T) {
	var b strings.Builder
	writeNext(&b, nextInfo{ui: "http://127.0.0.1:7317", grpc: "http://127.0.0.1:4317", empty: true})
	for _, want := range []string{"No runs yet", "dropped on ingest", "open http://127.0.0.1:7317", `eval "$(swarmwatch env claude-code)"`, "swarmwatch wrap -- claude", "swarmwatch demo"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("empty database: lacks %q:\n%s", want, b.String())
		}
	}
	b.Reset()
	writeNext(&b, nextInfo{ui: "http://127.0.0.1:17317", grpc: "http://127.0.0.1:14317", empty: true, opened: true, token: true})
	if s := b.String(); !strings.Contains(s, "env -grpc http://127.0.0.1:14317 claude-code") || !strings.Contains(s, "wrap -grpc http://127.0.0.1:14317 -- claude") ||
		strings.Contains(s, "open http") || !strings.Contains(s, "ingest token") {
		t.Errorf("non-default port, opened, token:\n%s", s)
	}
	b.Reset()
	writeNext(&b, nextInfo{ui: "http://127.0.0.1:7327", demo: true, dataDir: "/tmp/d"})
	if s := b.String(); !strings.Contains(s, "Demo data") || !strings.Contains(s, "swarmwatch serve --open") || !strings.Contains(s, "rm -r /tmp/d") {
		t.Errorf("demo:\n%s", s)
	}
	b.Reset()
	writeNext(&b, nextInfo{ui: "http://127.0.0.1:7317", opened: true})
	if strings.TrimSpace(b.String()) != "" {
		t.Errorf("runs present and browser opened: %q", b.String())
	}
	if got := browserURL("[::]:7317"); got != "http://127.0.0.1:7317" {
		t.Errorf("browserURL = %s", got)
	}
}
