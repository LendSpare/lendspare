package app

import (
	"log"
	"sync"

	"github.com/LendSpare/lendspare/internal/proc"
)

var inhibitFailed sync.Once

// startKeepAwake holds a logind idle inhibitor (never one that blocks the person's own
// suspend). The inhibitor lasts as long as `cat` reads our pipe: closing it, or this process
// dying, ends both without leaving a child behind.
func startKeepAwake() (func(), error) {
	cmd := proc.Command("systemd-inhibit", "--what=idle", "--who=LendSpare",
		"--why=Transferring files of a shared folder", "cat")
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err // no systemd here
	}
	return func() {
		_ = pipe.Close()
		if err := cmd.Wait(); err != nil {
			inhibitFailed.Do(func() { log.Printf("[files] systemd-inhibit could not keep the computer awake: %v", err) })
		}
	}, nil
}
