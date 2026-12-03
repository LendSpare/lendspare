package app

import (
	"errors"
	"log"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// --unsafe-auto-allow-sites, for automated testing: the computer answers its own "may this
// site reach this folder?" with Allow. It removes the person from the main security boundary,
// so it exists only as a command-line flag of the running program: no config field, environment
// variable, settings call or link sets it. Everything else still applies (connection pairing,
// folder grants to the connection, read-only folders, an earlier Deny, replace questions).

const unsafeAutoAllowFlag = "unsafe-auto-allow-sites"

const unsafeAutoAllowWarning = "[UNSAFE] --" + unsafeAutoAllowFlag + " is on: ANY site that reaches a shared folder " +
	"through your connections is allowed in WITHOUT asking you (read, and write where the folder is writable). " +
	"For automated testing only."

// refuseUnsafeAutoAllow: never in the builds a person just double-clicks, where nobody sees the log.
func refuseUnsafeAutoAllow(packaged, tray bool) error {
	switch {
	case packaged:
		return errors.New("--" + unsafeAutoAllowFlag + " is not available in the packaged (Microsoft Store) app")
	case tray:
		return errors.New("--" + unsafeAutoAllowFlag + " is not available with the tray icon: add --no-tray")
	}
	return nil
}

// autoAllow grants what the person would have been asked about. The grant is an ordinary one:
// listed under "Sites allowed in", revocable, and still there without the flag.
func (fsv *filesService) autoAllow(site, fingerprint, siteName, share, mode string) error {
	if err := fsv.store.grant(site, fingerprint, siteName, share, mode); err != nil {
		return refuse("not_saved", i18n.T("status.error.permissionNotSaved"))
	}
	// The name is the site's own claim: quoted, so it cannot forge log lines.
	log.Printf("[UNSAFE] --%s: allowed site %q (code %s) %s access to the shared folder %q without asking",
		unsafeAutoAllowFlag, siteName, fingerprint, mode, share)
	return nil
}
