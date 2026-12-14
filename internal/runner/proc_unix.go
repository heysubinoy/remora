//go:build !windows

package runner

import (
	"os/exec"
	"syscall"
)

// Run each step in its own process group so cancellation also kills the
// processes it spawned (test runners, servers started in the background...).
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
