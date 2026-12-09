//go:build linux || darwin

package platform

import (
	"os"
	"syscall"
)

func ProfileLockFile(root string) (*os.File, error) { return os.Open(root) }

func TryLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func TryReadLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
}
