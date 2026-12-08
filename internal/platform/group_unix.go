//go:build linux || darwin

package platform

import (
	"os/exec"
	"syscall"
)

func CommandGroup(cmd *exec.Cmd, resident bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if resident {
		cmd.SysProcAttr = residentProcessGroup()
	}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
