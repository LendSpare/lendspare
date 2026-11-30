//go:build !windows

package app

import "errors"

// trayIconVisible: only Windows hides tray icons by default; elsewhere it is not known.
func trayIconVisible() (bool, bool) { return false, false }

func openTaskbarSettings() error { return errors.New("only on Windows") }
