//go:build !linux && !darwin

package diskguard

import "errors"

// Statfs is not implemented on this platform; the guard fails open.
func Statfs(string) (free, total uint64, err error) {
	return 0, 0, errors.New("statfs not supported on this platform")
}
