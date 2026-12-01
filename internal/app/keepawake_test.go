package app

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type awakeCount struct{ started, stopped atomic.Int32 }

func countingKeepAwake(linger time.Duration) (*keepAwake, *awakeCount) {
	c := &awakeCount{}
	k := &keepAwake{linger: linger, start: func() (func(), error) {
		c.started.Add(1)
		return func() { c.stopped.Add(1) }, nil
	}}
	return k, c
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestKeepAwakeIsAskedOnceAndLetGoWhenIdle(t *testing.T) {
	k, c := countingKeepAwake(time.Millisecond)
	first, second := k.hold(), k.hold()
	first()
	first() // twice is once
	time.Sleep(20 * time.Millisecond)
	if c.started.Load() != 1 || c.stopped.Load() != 0 {
		t.Fatalf("one transfer still runs: started %d, stopped %d", c.started.Load(), c.stopped.Load())
	}
	second()
	waitFor(t, "not let go", func() bool { return c.stopped.Load() == 1 })
	k.hold()()
	waitFor(t, "not asked and let go again", func() bool { return c.started.Load() == 2 && c.stopped.Load() == 2 })
}

func TestKeepAwakeLingersBetweenTransfers(t *testing.T) {
	k, c := countingKeepAwake(time.Hour)
	for range 5 {
		k.hold()()
	}
	if c.started.Load() != 1 || c.stopped.Load() != 0 {
		t.Fatalf("started %d, stopped %d", c.started.Load(), c.stopped.Load())
	}
}

func TestKeepAwakeFailureAndNilDoNothing(t *testing.T) {
	var none *keepAwake
	none.hold()()
	k := &keepAwake{linger: time.Millisecond, start: func() (func(), error) { return nil, errors.New("no systemd") }}
	k.hold()()
	k.hold()()
}

// A file read and a file write hold the computer awake; looking around does not.
func TestOnlyTransfersKeepTheComputerAwake(t *testing.T) {
	fsv, _ := testFiles(t)
	k, c := countingKeepAwake(time.Millisecond)
	fsv.awake = k
	writableShare(t, fsv, conflictNever)
	s := newSite(t, "site.com")
	serve(t, fsv, s, "write", map[string]any{"op": "mkdir", "share": "sqlbackups", "path": "d"}, nil)
	fsv.asker.answer(fsv.asker.open()[0].ID, answerAllow)
	for _, req := range []map[string]any{{"op": "shares"}, {"op": "list", "share": "sqlbackups"},
		{"op": "stat", "share": "sqlbackups", "path": "2025"}} {
		serve(t, fsv, s, "read", req, nil)
	}
	if c.started.Load() != 0 {
		t.Fatal("kept awake without a transfer")
	}
	serve(t, fsv, s, "read", map[string]any{"op": "read", "share": "sqlbackups", "path": "2025/08/db.sql.gz"}, nil)
	waitFor(t, "read", func() bool { return c.started.Load() == 1 && c.stopped.Load() == 1 })
	data := []byte("hello")
	serve(t, fsv, s, "write", writeReq("new.txt", data, time.Now(), "never"), data)
	waitFor(t, "write", func() bool { return c.started.Load() == 2 && c.stopped.Load() == 2 })
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active != 0 {
		t.Fatalf("%d transfers never released", k.active)
	}
}

// The platform's own helper starts and stops without hanging, whether or not it can help here.
func TestPlatformKeepAwakeStartsAndStops(t *testing.T) {
	stop, err := startKeepAwake()
	if err != nil {
		t.Skipf("not available here: %v", err)
	}
	stop()
}
