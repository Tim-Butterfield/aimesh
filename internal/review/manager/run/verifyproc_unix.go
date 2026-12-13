//go:build unix

package run

import (
	"os/exec"
	"syscall"
)

// isolateVerifyProcess starts a verification command in its own process group and, on cancellation or
// timeout, kills the whole group, so grandchildren (test binaries, make jobs) die with the shell
// instead of holding its output pipe open.
func isolateVerifyProcess(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		if c.Process == nil {
			return nil
		}
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}
