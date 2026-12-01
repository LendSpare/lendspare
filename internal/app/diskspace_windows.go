package app

import (
	"syscall"
	"unsafe"
)

var pGetDiskFreeSpaceEx = kernel32.NewProc("GetDiskFreeSpaceExW")

func diskUsage(dir string) (diskSpace, bool) {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return diskSpace{}, false
	}
	var s diskSpace
	r, _, _ := pGetDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&s.Free)),
		uintptr(unsafe.Pointer(&s.Total)), 0)
	return s, r != 0
}
