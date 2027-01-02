//go:build windows

package app

import (
	"os"

	"github.com/LendSpare/lendspare/internal/proc"
)

func replaceSelf(exe string, env []string) error {
	cmd := proc.Command(exe, os.Args[1:]...)
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
