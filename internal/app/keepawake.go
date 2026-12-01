package app

import (
	"log"
	"sync"
	"time"
)

// While a shared folder's file is being transferred the computer must not go to idle sleep.
// Transfers are counted; the system is asked once for all of them and let go a little after
// the last one, so a sync of many small files does not ask again for each. This cannot wake
// a computer that already sleeps.

const keepAwakeLinger = 30 * time.Second

type keepAwake struct {
	mu     sync.Mutex
	active int
	stop   func() // set while the system is asked to stay awake
	timer  *time.Timer
	linger time.Duration
	start  func() (stop func(), err error)
	failed bool // logged once
}

func newKeepAwake() *keepAwake { return &keepAwake{linger: keepAwakeLinger, start: startKeepAwake} }

// hold marks one transfer in progress until release is called. A nil keepAwake does nothing.
func (k *keepAwake) hold() (release func()) {
	if k == nil {
		return func() {}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.active++
	if k.timer != nil {
		k.timer.Stop()
		k.timer = nil
	}
	if k.stop == nil {
		stop, err := k.start()
		if err == nil {
			k.stop = stop
		} else if !k.failed {
			k.failed = true
			log.Printf("[files] cannot keep the computer awake during transfers: %v", err)
		}
	}
	return sync.OnceFunc(k.release)
}

func (k *keepAwake) release() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active--; k.active == 0 && k.stop != nil {
		k.timer = time.AfterFunc(k.linger, k.letGo)
	}
}

func (k *keepAwake) letGo() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active == 0 && k.stop != nil {
		k.stop()
		k.stop = nil
	}
}
