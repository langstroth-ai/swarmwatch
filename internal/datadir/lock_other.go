//go:build !unix

package datadir

import (
	"errors"
	"os"
)

// No advisory locking off unix: the guard is best effort there.
var errWouldBlock = errors.New("would block")

func lockFile(*os.File) error   { return nil }
func unlockFile(*os.File) error { return nil }
