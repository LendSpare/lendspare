//go:build !windows && !darwin && !linux

package app

import (
	"errors"

	"github.com/LendSpare/lendspare/internal/i18n"
)

func autostartEnabled() bool { return false }

func setAutostart(bool) error { return errors.New(i18n.T("status.error.autostartUnsupported")) }

func autostartNote() string { return "" }
