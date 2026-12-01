//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// diskSpace is the free and total space where recordings go, in bytes (-1 if unknown).
func diskSpace(path string) (free, total int64) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return -1, -1
	}
	var f, t uint64
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&t)), 0)
	if r == 0 {
		return -1, -1
	}
	return int64(f), int64(t)
}
