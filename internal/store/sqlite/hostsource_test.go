package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// A host first reported under a per-source ingest token is bound to it:
// another token (or the shared one) cannot keep it alive or mark it offline.
func TestHostLivenessIsBoundToItsSource(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Unix(1_700_000_000, 0)
	rec := func(h model.HostLiveness) {
		t.Helper()
		if err := st.RecordHostLiveness(ctx, []model.HostLiveness{h}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (last, off int64, src string) {
		t.Helper()
		if err := st.DB().QueryRowContext(ctx, `SELECT last_seen_ns, offline_ns, source FROM host_liveness WHERE host_id = 'home-server'`).Scan(&last, &off, &src); err != nil {
			t.Fatal(err)
		}
		return
	}
	rec(model.HostLiveness{HostID: "home-server", LastSeen: t0, Source: "home-server-token"})
	rec(model.HostLiveness{HostID: "home-server", LastSeen: t0.Add(time.Hour), Source: "laptop-token"})
	rec(model.HostLiveness{HostID: "home-server", OfflineAt: t0.Add(time.Hour)}) // shared token
	if last, off, src := read(); last != t0.UnixNano() || off != 0 || src != "home-server-token" {
		t.Fatalf("another source changed the host: last %d off %d source %q", last, off, src)
	}
	rec(model.HostLiveness{HostID: "home-server", LastSeen: t0.Add(time.Hour), Source: "home-server-token"})
	if last, _, _ := read(); last != t0.Add(time.Hour).UnixNano() {
		t.Errorf("its own source could not refresh it: %d", last)
	}
}
