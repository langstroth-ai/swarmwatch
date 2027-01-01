//go:build !unix

package ligus

import (
	"errors"
	"os"
)

func openSource(path string, noFollow bool) (*os.File, error) {
	if noFollow {
		if st, err := os.Lstat(path); err != nil {
			return nil, err
		} else if !st.Mode().IsRegular() {
			return nil, os.ErrNotExist
		}
	}
	return os.Open(path)
}

func isSkippable(err error) bool { return errors.Is(err, os.ErrNotExist) }
