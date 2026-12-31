package app

import (
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var pGetFileInformationByHandleEx = kernel32.NewProc("GetFileInformationByHandleEx")

// fileBasicInfo is FILE_BASIC_INFO: times in 100 ns since 1601.
type fileBasicInfo struct {
	Creation, LastAccess, LastWrite, Change int64
	Attributes                              uint32
	_                                       uint32
}

// fileStamp: the file's number on its disk and when it last changed in any way (NTFS change
// time, which Explorer does not show); zero values where the system does not say.
func fileStamp(f *os.File, _ os.FileInfo) (string, time.Time) {
	h := syscall.Handle(f.Fd())
	number := ""
	var info syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(h, &info) == nil {
		number = fmt.Sprintf("%x-%x-%x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
	}
	var basic fileBasicInfo
	if r, _, _ := pGetFileInformationByHandleEx.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&basic)), unsafe.Sizeof(basic)); r == 0 || basic.Change <= 0 {
		return number, time.Time{}
	}
	const epoch1601 = 116444736000000000
	return number, time.Unix(0, (basic.Change-epoch1601)*100)
}

// volumeOf names the disk a folder is on, "" when unknown.
func volumeOf(dir string) string {
	f, err := os.Open(dir)
	if err != nil {
		return ""
	}
	defer f.Close()
	var info syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info) != nil {
		return ""
	}
	return fmt.Sprintf("%x", info.VolumeSerialNumber)
}
