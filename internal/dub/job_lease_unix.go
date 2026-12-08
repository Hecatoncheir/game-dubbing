//go:build linux || darwin

package dub

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"game-dubbing/internal/platform"
)

func createJobLease(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = platform.TryLock(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func jobLeaseHeld(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	err = platform.TryLock(f)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

func startJobProcess(cmd *exec.Cmd, lease *os.File) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{lease}
	return cmd.Start()
}

func workerLease() (*os.File, error) {
	syscall.CloseOnExec(3)
	return os.NewFile(3, "alive"), nil
}
