//go:build windows

package workspace

import (
	"io/fs"
	"os"
	"syscall"
)

// noFollowFlag is 0: Windows has no O_NOFOLLOW. Confinement rests on os.Root plus the explicit
// reparse-point check in isReparse, which also catches junctions and mount points.
const noFollowFlag = 0

// nonBlockFlag is 0: Windows has no FIFO a plain open could block on.
const nonBlockFlag = 0

// linkCount returns the number of directory entries naming the open file f, read from its handle.
// A file with more than one link may also be named by a protected path outside the workspace, which
// name-based exclusion cannot see.
func linkCount(f *os.File, _ fs.FileInfo) (uint64, bool) {
	var d syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &d); err != nil {
		return 0, false
	}
	return uint64(d.NumberOfLinks), true
}
