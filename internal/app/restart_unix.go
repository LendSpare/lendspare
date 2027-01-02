//go:build !windows

package app

import (
	"os"
	"syscall"
)

// replaceSelf makes this very process the new copy of the program: a child would be stopped
// with the service (systemd) or the agent (launchd) this one runs as. It returns only on failure.
func replaceSelf(exe string, env []string) error {
	return syscall.Exec(exe, append([]string{exe}, os.Args[1:]...), env)
}
