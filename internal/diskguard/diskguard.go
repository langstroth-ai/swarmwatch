// Package diskguard watches free space on the data volume so ingest can be
// refused (retryably) before SQLite writes start failing with a full disk
// (docs/adr/0006-resilience.md).
package diskguard

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrLow is returned by Admit while free space is below the threshold.
var ErrLow = errors.New("disk space low on the data volume")

// hysteresis: once low, ingest resumes only above threshold × (1+hysteresis).
const hysteresis = 0.10

// Guard tracks free space on Path.
type Guard struct {
	Path           string
	MinFreeBytes   uint64
	MinFreePercent float64
	// Statfs returns free (available to unprivileged users) and total
	// bytes; the platform's statfs when nil.
	Statfs func(path string) (free, total uint64, err error)

	low         atomic.Bool
	free, total atomic.Uint64
	mu          sync.Mutex
	err         error
}

// Validate refuses a percentage that is not a number in [0, 100): 100 or
// more would refuse all ingest, NaN would switch the guard off.
func (g *Guard) Validate() error {
	if !(g.MinFreePercent >= 0 && g.MinFreePercent < 100) {
		return fmt.Errorf("min free percent %v: want 0 <= p < 100", g.MinFreePercent)
	}
	return nil
}

// Enabled reports whether any threshold is set.
func (g *Guard) Enabled() bool { return g != nil && (g.MinFreeBytes > 0 || g.MinFreePercent > 0) }

func (g *Guard) threshold(total uint64) uint64 {
	t := g.MinFreeBytes
	if p := uint64(float64(total) * g.MinFreePercent / 100); p > t {
		t = p
	}
	return t
}

// Check samples free space once and updates the state.
func (g *Guard) Check() {
	statfs := g.Statfs
	if statfs == nil {
		statfs = Statfs
	}
	free, total, err := statfs(g.Path)
	g.mu.Lock()
	g.err = err
	g.mu.Unlock()
	if err != nil {
		g.low.Store(false) // fail open: unknown is not full
		return
	}
	g.free.Store(free)
	g.total.Store(total)
	if !g.Enabled() {
		g.low.Store(false)
		return
	}
	th := g.threshold(total)
	switch {
	case free < th:
		g.low.Store(true)
	case free >= th+uint64(float64(th)*hysteresis):
		g.low.Store(false)
	}
}

// Low reports whether free space is below the threshold.
func (g *Guard) Low() bool { return g != nil && g.low.Load() }

// Admit returns ErrLow while low.
func (g *Guard) Admit() error {
	if g.Low() {
		return fmt.Errorf("%w (%d bytes free): retry later", ErrLow, g.free.Load())
	}
	return nil
}

// Free returns the last sample.
func (g *Guard) Free() (free, total uint64) { return g.free.Load(), g.total.Load() }

// Err returns the last statfs error.
func (g *Guard) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

// Run samples every interval until ctx ends; onChange is called when the
// low state flips.
func (g *Guard) Run(ctx context.Context, every time.Duration, onChange func(low bool, free uint64)) {
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	was := g.Low()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.Check()
			if now := g.Low(); now != was {
				was = now
				if onChange != nil {
					f, _ := g.Free()
					onChange(now, f)
				}
			}
		}
	}
}

// ParseBytes parses "512MiB", "1GiB", "100MB", "2048".
func ParseBytes(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	units := []struct {
		suf string
		mul float64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40}, {"KB", 1e3}, {"MB", 1e6}, {"GB", 1e9}, {"TB", 1e12}, {"B", 1}}
	mul := 1.0
	for _, u := range units {
		if strings.HasSuffix(s, u.suf) {
			s, mul = strings.TrimSpace(strings.TrimSuffix(s, u.suf)), u.mul
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || !(f >= 0) || math.IsInf(f, 0) || f*mul >= 1<<63 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return uint64(f * mul), nil
}
