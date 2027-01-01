// Package datadir guards a swarmwatch data directory: one server per
// directory (the single-writer model), and no restore while one runs.
package datadir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrLocked means another process holds the data directory.
var ErrLocked = errors.New("the data directory is in use by another swarmwatch process (stop it first)")

// Lock is a held data-directory lock.
type Lock struct{ f *os.File }

// Acquire takes the advisory lock <dir>/.lock without waiting. The lock is
// released by Release or when the process exits (also on a crash).
func Acquire(dir string) (*Lock, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		if errors.Is(err, errWouldBlock) {
			return nil, fmt.Errorf("%s: %w", dir, ErrLocked)
		}
		return nil, err
	}
	_ = f.Truncate(0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	return &Lock{f: f}, nil
}

// Release drops the lock.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = unlockFile(l.f)
	err := l.f.Close()
	l.f = nil
	return err
}

// Tighten makes dir private to its owner (0700) when it is readable or
// writable by others: it holds the database, the salt and backups. It is
// best effort: a directory this process does not own (a volume mounted with
// a group, e.g. Kubernetes fsGroup) is left as it is, and changed reports
// whether the mode was changed.
func Tighten(dir string) (changed bool, err error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	if fi.Mode().Perm()&0o077 == 0 {
		return false, nil
	}
	if err := os.Chmod(dir, fi.Mode().Perm()&0o700|0o700); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
