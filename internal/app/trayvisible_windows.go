package app

import (
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// Windows 11 keeps each tray icon's setting under HKCU\Control Panel\NotifyIconSettings\<id>:
// ExecutablePath, and IsPromoted = 1 once the person chose to show it on the taskbar. A program
// may not set it for itself; it can read it, and tell the person while its icon is hidden -
// a LendSpare nobody can see is worse than none.

const (
	notifyIconSettings   = `Control Panel\NotifyIconSettings`
	keyEnumerateSubKeys  = 0x8
	errorNoMoreItems     = 259
	maxRegistryValueSize = 2048
)

// trayIconVisible: (visible, known). known is false where Windows keeps no such entry (Windows
// 10, or before the icon was first shown).
func trayIconVisible() (bool, bool) {
	exe, err := os.Executable()
	if err != nil {
		return false, false
	}
	return trayIconVisibleFor(exe)
}

func trayIconVisibleFor(exe string) (bool, bool) {
	var root syscall.Handle
	if r, _, _ := pRegOpenKeyEx.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(utf16(notifyIconSettings))), 0,
		keyEnumerateSubKeys|keyQueryValue, uintptr(unsafe.Pointer(&root))); r != 0 {
		return false, false
	}
	defer pRegCloseKey.Call(uintptr(root))
	for i := uint32(0); ; i++ {
		name := make([]uint16, 256)
		size := uint32(len(name))
		r, _, _ := pRegEnumKeyEx.Call(uintptr(root), uintptr(i), uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&size)), 0, 0, 0, 0)
		if r == errorNoMoreItems || r != 0 {
			return false, false
		}
		var sub syscall.Handle
		if r, _, _ := pRegOpenKeyEx.Call(uintptr(root), uintptr(unsafe.Pointer(&name[0])), 0, keyQueryValue, uintptr(unsafe.Pointer(&sub))); r != 0 {
			continue
		}
		path := expandKnownFolder(regString(sub, "ExecutablePath"))
		if strings.EqualFold(path, exe) {
			promoted := regDWORD(sub, "IsPromoted")
			pRegCloseKey.Call(uintptr(sub))
			return promoted == 1, true
		}
		pRegCloseKey.Call(uintptr(sub))
	}
}

// Windows may write the path with a known folder's id for its start, e.g.
// {F1B32785-6FBA-4FCF-9D55-7B8E7F157091}\LendSpare\lendspare.exe for %LOCALAPPDATA%.
var knownFolders = map[string]func() string{
	"{F1B32785-6FBA-4FCF-9D55-7B8E7F157091}": func() string { return os.Getenv("LOCALAPPDATA") },
	"{3EB685DB-65F9-4CF6-A03A-E3EF65729F3D}": func() string { return os.Getenv("APPDATA") },
	"{6D809377-6AF0-444B-8957-A3773F02200E}": func() string { return os.Getenv("ProgramFiles") },
	"{7C5A40EF-A0FB-4BFC-874A-C0F2E0B9FA8E}": func() string { return os.Getenv("ProgramFiles(x86)") },
	"{374DE290-123F-4565-9164-39C4925E467B}": func() string { return os.Getenv("USERPROFILE") + `\Downloads` },
}

func expandKnownFolder(path string) string {
	if !strings.HasPrefix(path, "{") {
		return path
	}
	id, rest, ok := strings.Cut(path, "}")
	if !ok {
		return path
	}
	if dir, known := knownFolders[strings.ToUpper(id+"}")]; known && dir() != "" {
		return dir() + rest
	}
	return path
}

func regString(key syscall.Handle, name string) string {
	buf := make([]uint16, maxRegistryValueSize/2)
	size := uint32(len(buf) * 2)
	if r, _, _ := pRegQueryValueEx.Call(uintptr(key), uintptr(unsafe.Pointer(utf16(name))), 0, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size))); r != 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func regDWORD(key syscall.Handle, name string) uint32 {
	var v, size uint32 = 0, 4
	if r, _, _ := pRegQueryValueEx.Call(uintptr(key), uintptr(unsafe.Pointer(utf16(name))), 0, 0,
		uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&size))); r != 0 {
		return 0
	}
	return v
}

// openTaskbarSettings opens Settings at the taskbar page, where tray icons are switched on.
func openTaskbarSettings() error {
	shellOpen("open", "ms-settings:taskbar", "")
	return nil
}
