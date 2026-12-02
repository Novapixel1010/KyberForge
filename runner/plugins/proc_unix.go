//go:build unix

package plugins

import (
	"os/exec"
	"syscall"
)

// setProcessGroup makes cancellation kill the whole process tree (e.g. a shell
// script and the ffmpeg it started), not just the direct child.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		return nil
	}
}
