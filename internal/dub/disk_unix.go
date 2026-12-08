//go:build linux || darwin

package dub

import "syscall"

func diskUsage(path string) capacity {
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) != nil || fs.Bfree > fs.Blocks {
		return capacity{}
	}
	block := uint64(fs.Bsize)
	return capacity{(fs.Blocks - fs.Bfree) * block, fs.Bavail * block, fs.Blocks * block}
}
