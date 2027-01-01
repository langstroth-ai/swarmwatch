package diskguard_test

import (
	"errors"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/diskguard"
)

func TestLowWithHysteresis(t *testing.T) {
	free := uint64(10 << 30)
	g := &diskguard.Guard{Path: "/x", MinFreeBytes: 1 << 30, MinFreePercent: 5,
		Statfs: func(string) (uint64, uint64, error) { return free, 100 << 30, nil }}
	// Threshold = max(1 GiB, 5% of 100 GiB) = 5 GiB.
	g.Check()
	if g.Low() || g.Admit() != nil {
		t.Fatal("low at 10 GiB free")
	}
	free = 4 << 30
	g.Check()
	if !g.Low() || !errors.Is(g.Admit(), diskguard.ErrLow) {
		t.Fatal("not low at 4 GiB free")
	}
	free = 5<<30 + 1 // above the threshold but inside the 10% band
	g.Check()
	if !g.Low() {
		t.Fatal("recovered without hysteresis")
	}
	free = 6 << 30
	g.Check()
	if g.Low() {
		t.Fatal("not recovered at 6 GiB")
	}
	if f, tot := g.Free(); f != 6<<30 || tot != 100<<30 {
		t.Fatalf("free %d total %d", f, tot)
	}
}

// A statfs error never blocks ingest (fail open: an unknown is not a full
// disk) but is visible.
func TestStatfsErrorFailsOpen(t *testing.T) {
	g := &diskguard.Guard{Path: "/x", MinFreeBytes: 1, Statfs: func(string) (uint64, uint64, error) { return 0, 0, errors.New("boom") }}
	g.Check()
	if g.Low() || g.Err() == nil {
		t.Fatalf("low=%v err=%v", g.Low(), g.Err())
	}
}

func TestRealStatfs(t *testing.T) {
	g := &diskguard.Guard{Path: t.TempDir(), MinFreeBytes: 1}
	g.Check()
	if err := g.Err(); err != nil {
		t.Skipf("statfs unsupported here: %v", err)
	}
	if f, tot := g.Free(); f == 0 || tot == 0 || f > tot {
		t.Fatalf("free %d total %d", f, tot)
	}
}

func TestParseBytes(t *testing.T) {
	for in, want := range map[string]uint64{"0": 0, "512MiB": 512 << 20, "1GiB": 1 << 30, "100MB": 100e6, "2048": 2048, "1.5GiB": 3 << 29} {
		got, err := diskguard.ParseBytes(in)
		if err != nil || got != want {
			t.Errorf("%s = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := diskguard.ParseBytes("lots"); err == nil {
		t.Error("garbage parsed")
	}
}
