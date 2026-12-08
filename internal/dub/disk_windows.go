package dub

import "golang.org/x/sys/windows"

func diskUsage(path string) capacity {
	dir, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return capacity{}
	}
	var available, total, free uint64
	if windows.GetDiskFreeSpaceEx(dir, &available, &total, &free) != nil || free > total {
		return capacity{}
	}
	return capacity{total - free, available, total}
}
