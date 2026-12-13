//go:build !unix

package run

import "os/exec"

// isolateVerifyProcess leaves the default cancellation, which kills the shell; verifyWaitDelay then
// bounds how long a surviving descendant can hold the output pipe open.
func isolateVerifyProcess(*exec.Cmd) {}
