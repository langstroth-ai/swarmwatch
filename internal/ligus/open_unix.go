//go:build unix

package ligus

import (
	"errors"
	"os"
	"syscall"
)

// openSource opens a facts file for reading without blocking on a FIFO
// (O_NONBLOCK has no effect on a regular file) and, for a directory
// source's entries, without following a symlink.
func openSource(path string, noFollow bool) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if noFollow {
		flags |= syscall.O_NOFOLLOW
	}
	return os.OpenFile(path, flags, 0)
}

// isSkippable reports an open error for an entry a directory source skips:
// a symlink (ELOOP under O_NOFOLLOW) or one that vanished.
func isSkippable(err error) bool {
	return errors.Is(err, syscall.ELOOP) || errors.Is(err, os.ErrNotExist)
}
