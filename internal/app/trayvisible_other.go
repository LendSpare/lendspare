//go:build !windows

package app

import (
	"errors"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// trayIconVisible: only Windows hides tray icons by default; elsewhere it is not known.
func trayIconVisible() (bool, bool) { return false, false }

func openTaskbarSettings() error { return errors.New(i18n.T("status.error.onlyWindows")) }
