package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

func TestCalibrateImport(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sw.db")
	var out bytes.Buffer
	if err := runCalibrate(context.Background(), []string{"-db", db, "import", testfixtures.Path("calibration", "offline-known-calibration.jsonl")}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "imported 55 offline items") {
		t.Fatalf("output %q", out.String())
	}
	st, err := sqlite.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, _ := st.Calibration(context.Background(), store.CalibrationFilter{Source: store.CalibrationOffline})
	if len(rows) != 55 || rows[0].Report.Source != "offline" || len(rows[0].Outcomes) != 1 || rows[0].Outcomes[0].JudgeModel == "" {
		t.Fatalf("rows: %d", len(rows))
	}
	if err := runCalibrate(context.Background(), []string{"-db", db, "nope"}, &out); err == nil {
		t.Fatal("bad subcommand accepted")
	}
}
