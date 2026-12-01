//go:build !windows

package main

import "syscall"

// diskSpace is the free and total space where recordings go, in bytes (-1 if unknown).
func diskSpace(path string) (free, total int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return -1, -1
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize)
}
