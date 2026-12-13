//go:build unix

package localstate

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedByCurrentUser reports whether fi belongs to the process's user. An owner that cannot be read is
// not the current user.
func ownedByCurrentUser(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
