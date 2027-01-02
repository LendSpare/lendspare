package app

import (
	"context"
	"time"
)

// What one session of the relay holds. Sessions are taken from the provider as they come, so
// none waits there unseen; only moving bytes needs one of the maxFileSessions slots, and a
// session gives its slot up while it waits for the site or the person. A site that went away
// without saying so then keeps nobody else from the folders.

const (
	maxFileSessions = 4  // transfers moving bytes at once
	maxOpenSessions = 16 // sessions of the relay at once, waiting ones included
)

// parkAfter: a site that lets this long pass without a chunk is waited for without a slot.
var parkAfter = 10 * time.Second

// holder is a transport whose session can wait without a slot.
type holder interface {
	work() // blocks until the session has a slot
	park() // gives the slot up
}

type sessionHold struct {
	slots   chan struct{}
	working bool // only the session's own goroutine reads or writes it
	ctx     context.Context
	cancel  context.CancelFunc
}

func newSessionHold(slots chan struct{}) *sessionHold {
	ctx, cancel := context.WithCancel(context.Background())
	return &sessionHold{slots: slots, ctx: ctx, cancel: cancel}
}

func (h *sessionHold) work() {
	if !h.working {
		h.slots <- struct{}{}
		h.working = true
	}
}

func (h *sessionHold) park() {
	if h.working {
		<-h.slots
		h.working = false
	}
}

func (h *sessionHold) end() {
	h.park()
	h.cancel()
}

func (h *sessionHold) leave() { h.cancel() }

// left: has another session taken this one's transfer over?
func (h *sessionHold) left() bool { return h.ctx.Err() != nil }

// pause sleeps for d, or less when the session is left.
func (h *sessionHold) pause(d time.Duration) {
	select {
	case <-h.ctx.Done():
	case <-time.After(d):
	}
}

func startWork(t filesTransport) {
	if h, ok := t.(holder); ok {
		h.work()
	}
}

func parkWork(t filesTransport) {
	if h, ok := t.(holder); ok {
		h.park()
	}
}

// leaveOf is how a later session ends this one's wait; nil when it cannot be ended.
func leaveOf(t filesTransport) func() {
	if h, ok := t.(interface{ leave() }); ok {
		return h.leave
	}
	return nil
}

// holdOf: a mailbox goes on with the hold of the session that named it.
func holdOf(t filesTransport) *sessionHold {
	if r, ok := t.(*relayTransport); ok {
		return r.sessionHold
	}
	return newSessionHold(make(chan struct{}, 1))
}
