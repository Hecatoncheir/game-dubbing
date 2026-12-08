//go:build linux || darwin

package dub

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
)

// ctime меняется и при замене файла с сохранением прежних размера и mtime.
// Для повторного запуска достаточно stat, без чтения звука и определения длительности.
type sourceStamp struct {
	Inode   uint64
	Size    int64
	Changed unix.Timespec
}

func stampSource(path string) (sourceStamp, error) {
	var st unix.Stat_t
	err := unix.Stat(path, &st)
	if errors.Is(err, os.ErrNotExist) {
		return sourceStamp{}, nil
	}
	if err != nil {
		return sourceStamp{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return sourceStamp{st.Ino, st.Size, st.Ctim}, nil
}
