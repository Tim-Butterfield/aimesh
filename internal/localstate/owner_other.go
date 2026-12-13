//go:build !unix

package localstate

import "io/fs"

// ownedByCurrentUser is true where ownership is not exposed as a user id. On Windows the temp
// directory is itself per user.
func ownedByCurrentUser(fs.FileInfo) bool { return true }
