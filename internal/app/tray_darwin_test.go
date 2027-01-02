//go:build darwin && cgo

package app

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
)

// The menu-bar icon is made by the main goroutine after it has waited for other things; the tests
// themselves run on goroutines of their own.
func init() { inMain = staysOnMainThread }

func staysOnMainThread() {
	for range 50 {
		var busy sync.WaitGroup
		for range 20 {
			busy.Go(func() { time.Sleep(time.Millisecond) })
		}
		_ = exec.Command("/usr/bin/true").Run()
		busy.Wait()
		if !onMainThread() {
			fmt.Println("the main goroutine left the main thread: the menu-bar icon would crash the program")
			os.Exit(1)
		}
	}
}
