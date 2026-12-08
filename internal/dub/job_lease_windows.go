package dub

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// Дескриптор наследуется рабочим процессом. Пока открыта хотя бы одна копия,
// Windows запрещает повторное открытие файла для записи.
func createJobLease(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func jobLeaseHeld(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, f.Close()
}

const leaseEnv = "GAME_DUBBING_JOB_HANDLE"

func startJobProcess(cmd *exec.Cmd, lease *os.File) error {
	var inherited windows.Handle
	parent := windows.CurrentProcess()
	if err := windows.DuplicateHandle(parent, windows.Handle(lease.Fd()), parent, &inherited, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return err
	}
	defer windows.CloseHandle(inherited)
	cmd.Env = append(cmd.Environ(), fmt.Sprintf("%s=%d", leaseEnv, inherited))
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP, AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(inherited)}}
	return cmd.Start()
}

func workerLease() (*os.File, error) {
	value, err := strconv.ParseUint(os.Getenv(leaseEnv), 10, 64)
	if err != nil {
		return nil, errors.New("нет дескриптора задания")
	}
	h := windows.Handle(value)
	if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), "alive"), nil
}
