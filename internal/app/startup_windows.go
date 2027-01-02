//go:build windows

package app

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Windows.ApplicationModel.StartupTask, called through its COM interfaces (the numbers are the
// methods' places in windows.applicationmodel.h). It works only inside the package.

const (
	startupTaskID    = "LendSpareStartup" // packaging/msix/AppxManifest.xml.in
	startupTaskClass = "Windows.ApplicationModel.StartupTask"

	comRelease           = 2
	startupGetAsync      = 7 // IStartupTaskStatics
	startupRequestEnable = 6 // IStartupTask
	startupDisable       = 7
	startupGetState      = 8
	asyncStatus          = 7 // IAsyncInfo
	asyncGetResults      = 8 // IAsyncOperation<T>

	roInitMultithreaded = 1
)

var (
	combase                 = syscall.NewLazyDLL("combase.dll")
	pRoInitialize           = combase.NewProc("RoInitialize")
	pRoUninitialize         = combase.NewProc("RoUninitialize")
	pRoGetActivationFactory = combase.NewProc("RoGetActivationFactory")
	pWindowsCreateString    = combase.NewProc("WindowsCreateString")
	pWindowsDeleteString    = combase.NewProc("WindowsDeleteString")

	iidStartupTaskStatics = syscall.GUID{Data1: 0xee5b60bd, Data2: 0xa148, Data3: 0x41a7, Data4: [8]byte{0xb2, 0x6e, 0xe8, 0xb8, 0x8a, 0x1e, 0x62, 0xf8}}
	iidAsyncInfo          = syscall.GUID{Data1: 0x36, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
)

type comObject struct{ vtbl *[16]uintptr }

func (o *comObject) call(method int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(o.vtbl[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if int32(r) < 0 {
		return fmt.Errorf("start with Windows: error 0x%08x", uint32(r))
	}
	return nil
}

func (o *comObject) release() { _ = o.call(comRelease) }

// wait polls an IAsyncOperation until it has finished.
func (o *comObject) wait() error {
	var info *comObject
	if err := o.call(0, uintptr(unsafe.Pointer(&iidAsyncInfo)), uintptr(unsafe.Pointer(&info))); err != nil {
		return err
	}
	defer info.release()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var status uint32
		if err := info.call(asyncStatus, uintptr(unsafe.Pointer(&status))); err != nil {
			return err
		}
		switch status {
		case 0: // started
		case 1:
			return nil
		default:
			return errors.New("start with Windows: Windows did not complete the request")
		}
	}
	return errors.New("start with Windows: Windows did not answer")
}

func hstring(s string) (uintptr, error) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var h uintptr
	if r, _, _ := pWindowsCreateString.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&h))); int32(r) < 0 {
		return 0, fmt.Errorf("start with Windows: error 0x%08x", uint32(r))
	}
	return h, nil
}

// withStartupTask runs f on the package's task, on a thread of its own: COM is set up per thread.
func withStartupTask(f func(task *comObject) error) error {
	if !isPackaged() {
		return errors.New("start with Windows: not a packaged LendSpare")
	}
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		done <- onStartupTask(f)
	}()
	return <-done
}

func onStartupTask(f func(task *comObject) error) error {
	if err := pRoInitialize.Find(); err != nil {
		return err
	}
	if r, _, _ := pRoInitialize.Call(roInitMultithreaded); int32(r) >= 0 {
		defer pRoUninitialize.Call()
	}
	class, err := hstring(startupTaskClass)
	if err != nil {
		return err
	}
	defer pWindowsDeleteString.Call(class)
	id, err := hstring(startupTaskID)
	if err != nil {
		return err
	}
	defer pWindowsDeleteString.Call(id)

	var statics, op, task *comObject
	if r, _, _ := pRoGetActivationFactory.Call(class, uintptr(unsafe.Pointer(&iidStartupTaskStatics)), uintptr(unsafe.Pointer(&statics))); int32(r) < 0 {
		return fmt.Errorf("start with Windows: error 0x%08x", uint32(r))
	}
	defer statics.release()
	if err := statics.call(startupGetAsync, id, uintptr(unsafe.Pointer(&op))); err != nil {
		return err
	}
	defer op.release()
	if err := op.wait(); err != nil {
		return err
	}
	if err := op.call(asyncGetResults, uintptr(unsafe.Pointer(&task))); err != nil {
		return err
	}
	defer task.release()
	return f(task)
}

// startupSeen keeps the answer for a moment: the settings page asks every three seconds.
var startupSeen struct {
	sync.Mutex
	state string
	at    time.Time
}

func startupState() string {
	if !isPackaged() {
		return ""
	}
	startupSeen.Lock()
	defer startupSeen.Unlock()
	if time.Since(startupSeen.at) < 5*time.Second {
		return startupSeen.state
	}
	var state uint32
	name := ""
	if err := withStartupTask(func(t *comObject) error { return t.call(startupGetState, uintptr(unsafe.Pointer(&state))) }); err == nil {
		name = startupName(state)
	}
	startupSeen.state, startupSeen.at = name, time.Now()
	return name
}

// setStartup switches the task and returns its state after that. Windows refuses to switch on what
// the person switched off in its own list; the state then stays "blocked".
func setStartup(on bool) (string, error) {
	var state uint32
	err := withStartupTask(func(t *comObject) error {
		if !on {
			if err := t.call(startupDisable); err != nil {
				return err
			}
			return t.call(startupGetState, uintptr(unsafe.Pointer(&state)))
		}
		var op *comObject
		if err := t.call(startupRequestEnable, uintptr(unsafe.Pointer(&op))); err != nil {
			return err
		}
		defer op.release()
		if err := op.wait(); err != nil {
			return err
		}
		return op.call(asyncGetResults, uintptr(unsafe.Pointer(&state)))
	})
	startupSeen.Lock()
	startupSeen.at = time.Time{}
	startupSeen.Unlock()
	if err != nil {
		return "", err
	}
	return startupName(state), nil
}
