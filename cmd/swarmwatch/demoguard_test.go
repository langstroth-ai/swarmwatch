package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// The demo's directory check runs before the data-directory lock, so it
// reads the database without migrating or writing it: a foreign or older
// database is refused and left exactly as it was.
func TestDemoDirCheckDoesNotMigrate(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "swarmwatch.db")
	h, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Exec(`CREATE TABLE notes (body TEXT)`); err != nil {
		t.Fatal(err)
	}
	h.Close()
	before, _ := os.ReadFile(db)
	if err := checkDemoDir(dir); err == nil || !strings.Contains(err.Error(), "not swarmwatch demo data") {
		t.Fatalf("foreign database: %v", err)
	}
	after, _ := os.ReadFile(db)
	if string(before) != string(after) {
		t.Error("the check changed the database")
	}
	if baks, _ := filepath.Glob(db + ".pre-migrate-*"); len(baks) != 0 {
		t.Errorf("the check wrote a pre-migration copy: %v", baks)
	}
}

// serve refuses to receive or scrape real telemetry into a database marked
// as demo data.
func TestServeRefusesReceiversOnDemoData(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "swarmwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, sqlite.MetaDataset, sqlite.DatasetDemo); err != nil {
		t.Fatal(err)
	}
	st.Close()
	var out lockedBuffer
	err = runServe(ctx, []string{"-data-dir", dir, "-listen", "127.0.0.1:0", "-otlp-grpc", "", "-otlp-http", "127.0.0.1:0"}, &out)
	if err == nil || !strings.Contains(err.Error(), "demo data") {
		t.Fatalf("serve with a receiver on demo data: %v", err)
	}
}
