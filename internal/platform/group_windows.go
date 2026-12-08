package platform

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func CommandGroup(cmd *exec.Cmd, resident bool) {
	// CommandContext завершает процесс при отмене запроса.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}
