//go:build !windows && !linux

package app

import (
	"errors"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// macOS associates a URL scheme with an application bundle (CFBundleURLTypes in Info.plist),
// which a bare executable cannot declare. Until LendSpare is packaged as an app bundle the link
// is not registered there; connecting by typing the code works, and so does `lendspare connect`.

func registerLink() error {
	return errors.New(i18n.T("status.error.linkNeedsApp"))
}

func unregisterLink() error { return nil }
