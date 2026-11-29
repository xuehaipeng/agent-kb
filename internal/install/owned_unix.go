//go:build unix

package install

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// ownedByUser reports whether a path is the current user's own (one that
// does not exist does not stand in the way).
func ownedByUser(p string) bool {
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	return !ok || int(sys.Uid) == os.Getuid()
}
