//go:build !unix && !windows

package workspace

import (
	"io/fs"
	"os"
)

// noFollowFlag is 0 where the platform has no O_NOFOLLOW. Confinement still rests on os.Root plus
// the explicit reparse-point check in isReparse.
const noFollowFlag = 0

// nonBlockFlag is 0 where the platform has no O_NONBLOCK open flag.
const nonBlockFlag = 0

// linkCount is unknowable here: the caller treats "not knowable" as "no hardlink rule to apply"
// rather than refusing every file.
func linkCount(*os.File, fs.FileInfo) (uint64, bool) { return 0, false }
