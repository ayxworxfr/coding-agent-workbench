//go:build unix

package claudecode

import (
	"os/exec"
	"syscall"
)

// configureProcess puts the CLI in its own process group so Abort kills the
// whole tree (claude plus any Bash tool children it started), not just the
// top-level process.
func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
