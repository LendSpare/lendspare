//go:build darwin

package app

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// "Start at Login": a per-user launchd agent (no admin rights, survives reboots and does
// not need the Login Items UI). The program is first copied to
// ~/Library/Application Support/LendSpare, so moving or deleting the download does not
// break it - the same reasoning as installSelf on Windows.

const launchAgentLabel = "com.lendspare.app"

func launchAgentPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(configDir(), launchAgentLabel+".plist")
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
}

func autostartEnabled() bool {
	_, err := os.Stat(launchAgentPath())
	return err == nil
}

func installedPath() string {
	home, err := os.UserHomeDir()
	base := configDir()
	if err == nil && home != "" {
		base = filepath.Join(home, "Library", "Application Support", "LendSpare")
	}
	return filepath.Join(base, "lendspare")
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func plistContent(path string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><false/>
	<key>ProcessType</key><string>Interactive</string>
</dict>
</plist>
`, launchAgentLabel, xmlText(path))
}

// setAutostart changes what the next login starts, not what runs now: launchd reads the folder
// then. Loading the agent at once would start a second copy, and unloading it would end this
// program when it is the agent itself.
func setAutostart(on bool) error {
	if !on {
		if err := os.Remove(launchAgentPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	path := installSelf()
	if path == "" {
		return errors.New(i18n.T("status.error.noProgramPath"))
	}
	if err := os.MkdirAll(filepath.Dir(launchAgentPath()), 0o755); err != nil {
		return err
	}
	return os.WriteFile(launchAgentPath(), []byte(plistContent(path)), 0o644)
}

func autostartNote() string { return "It starts by itself at your next login.\n" }
