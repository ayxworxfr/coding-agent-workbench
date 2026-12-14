//go:build !unix

package claudecode

import "os/exec"

// configureProcess keeps the default CommandContext cancellation on platforms
// without process groups. Abort still kills the Claude CLI process itself.
func configureProcess(cmd *exec.Cmd) {}
