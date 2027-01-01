//go:build linux || darwin

package diskguard

import "syscall"

// Statfs returns the bytes available to unprivileged users and the total.
func Statfs(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize) // int64 on linux, uint32 on darwin
	return st.Bavail * bs, st.Blocks * bs, nil
}
