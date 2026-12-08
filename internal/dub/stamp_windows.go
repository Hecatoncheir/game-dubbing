package dub

import (
	"os"

	"golang.org/x/sys/windows"
)

type sourceStamp struct {
	Inode   uint64
	Size    uint64
	Written windows.Filetime
}

func stampSource(path string) (sourceStamp, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return sourceStamp{}, nil
	}
	if err != nil {
		return sourceStamp{}, err
	}
	defer f.Close()
	var st windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &st); err != nil {
		return sourceStamp{}, err
	}
	return sourceStamp{uint64(st.FileIndexHigh)<<32 | uint64(st.FileIndexLow), uint64(st.FileSizeHigh)<<32 | uint64(st.FileSizeLow), st.LastWriteTime}, nil
}
