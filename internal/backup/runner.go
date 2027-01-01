package backup

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Runner takes a backup every Interval (measured from the newest backup in
// Dir, so a restart does not reset the clock) and keeps the newest Keep.
type Runner struct {
	DBPath, Salt, Dir, Version string
	Interval                   time.Duration
	Keep                       int
	Log                        *slog.Logger
	// Precheck, when set, runs before each backup; an error skips it (e.g.
	// not enough free disk for a copy of the database).
	Precheck func() error

	mu       sync.Mutex
	last     time.Time
	failures atomic.Int64
}

// Last returns when the newest backup was taken (zero if none).
func (r *Runner) Last() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// Failures counts failed backup attempts.
func (r *Runner) Failures() int64 { return r.failures.Load() }

// Init reads the newest existing backup's time.
func (r *Runner) Init() {
	if e, ok, err := Latest(r.Dir); err == nil && ok {
		r.mu.Lock()
		r.last = e.Manifest.Created
		r.mu.Unlock()
	}
}

// Due reports whether a backup is due at now.
func (r *Runner) Due(now time.Time) bool {
	last := r.Last()
	// A newest backup dated in the future (the clock was wrong when it was
	// taken) must not hold scheduled backups off until the clock catches up.
	return last.IsZero() || now.Before(last) || now.Sub(last) >= r.Interval
}

// Once takes one backup now and prunes.
func (r *Runner) Once(ctx context.Context, now time.Time) (string, error) {
	if r.Precheck != nil {
		if err := r.Precheck(); err != nil {
			r.failures.Add(1)
			return "", err
		}
	}
	dir, m, err := Create(ctx, r.DBPath, r.Salt, r.Dir, r.Version, now)
	if err != nil {
		r.failures.Add(1)
		return "", err
	}
	r.mu.Lock()
	r.last = m.Created
	r.mu.Unlock()
	if err := Prune(r.Dir, r.Keep); err != nil && r.Log != nil {
		r.Log.Warn("backup prune", "err", err)
	}
	return dir, nil
}

// Run checks every minute (or Interval, if shorter) until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	if r.Interval <= 0 {
		return
	}
	r.Init()
	tick := min(time.Minute, r.Interval)
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if now := time.Now(); r.Due(now) {
			if dir, err := r.Once(ctx, now); err != nil {
				if ctx.Err() == nil && r.Log != nil {
					r.Log.Error("backup failed", "err", err)
				}
			} else if r.Log != nil {
				r.Log.Info("backup written", "dir", dir)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
