//go:build windows

package app

import (
	"sync"
	"syscall"
	"unsafe"
)

var pRtlGetVersion = syscall.NewLazyDLL("ntdll.dll").NewProc("RtlGetVersion")

// windowsRelease is 10 or 11, or 0 when it cannot be told. RtlGetVersion, unlike GetVersionEx,
// does not depend on what the program's manifest says it supports.
var windowsRelease = sync.OnceValue(func() int {
	var v struct {
		size, major, minor, build, platform uint32
		servicePack                         [128]uint16
	}
	v.size = uint32(unsafe.Sizeof(v))
	if pRtlGetVersion.Find() != nil {
		return 0
	}
	if r, _, _ := pRtlGetVersion.Call(uintptr(unsafe.Pointer(&v))); r != 0 {
		return 0
	}
	return releaseOf(v.major, v.build)
})
