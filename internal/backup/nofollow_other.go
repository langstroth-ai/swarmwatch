//go:build !unix

package backup

// oNoFollow is 0 where there is no O_NOFOLLOW (Windows). Files are created
// with O_EXCL, which fails on any existing path, a symlink included, and
// the symlink checks (Lstat) run before.
const oNoFollow = 0
