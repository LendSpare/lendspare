package app

import (
	"fmt"
	"runtime"
)

var pSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001 // not the display: it may switch off
)

// startKeepAwake: the state belongs to the thread that sets it, so one locked thread sets it,
// waits, and clears it.
func startKeepAwake() (func(), error) {
	started, done, cleared := make(chan error, 1), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(cleared)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if previous, _, err := pSetThreadExecutionState.Call(esContinuous | esSystemRequired); previous == 0 {
			started <- fmt.Errorf("SetThreadExecutionState: %w", err)
			return
		}
		started <- nil
		<-done
		pSetThreadExecutionState.Call(esContinuous)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return func() { close(done); <-cleared }, nil
}
