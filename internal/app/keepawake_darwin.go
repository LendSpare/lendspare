package app

import (
	"os"
	"strconv"

	"github.com/LendSpare/lendspare/internal/proc"
)

func startKeepAwake() (func(), error) {
	// -w: caffeinate leaves with us even when we exit without releasing it.
	cmd := proc.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}, nil
}
