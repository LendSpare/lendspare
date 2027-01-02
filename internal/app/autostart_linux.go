//go:build linux

package app

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/LendSpare/lendspare/internal/i18n"
	"github.com/LendSpare/lendspare/internal/proc"
)

// "Start when I log in" on Ubuntu and other systemd desktops: a per-user unit (no root),
// started with the user's session. The program is copied to ~/.local/bin first, so moving
// the download does not break it.

func unitPath() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base = configDir()
	}
	return filepath.Join(base, "systemd", "user", "lendspare.service")
}

func autostartEnabled() bool {
	_, err := os.Stat(unitPath())
	return err == nil
}

func installedPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "lendspare")
}

func unitContent(path string) string {
	return fmt.Sprintf(`[Unit]
Description=LendSpare (shared folders and spare compute)
After=network-online.target

[Service]
ExecStart=%s
%sRestart=on-failure
RestartSec=10
NoNewPrivileges=yes

[Install]
WantedBy=default.target
`, unitQuote(path), unitEnvironment())
}

// unitEnvironment carries this program's own variables over: with another LENDSPARE_CONFIG_DIR
// the service would be a second, unconnected computer.
func unitEnvironment() string {
	var b strings.Builder
	for _, k := range []string{"LENDSPARE_CONFIG_DIR", "LENDSPARE_SECRETS", "LENDSPARE_ENGINE", "LENDSPARE_IMAGE"} {
		if v := os.Getenv(k); v != "" && !strings.ContainsAny(v, "\n\r") {
			b.WriteString("Environment=" + unitQuote(k+"="+v) + "\n")
		}
	}
	return b.String()
}

// unitQuote writes a value as one word of a unit file (systemd.service, "Command lines").
func unitQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(s) + `"`
}

// setAutostart changes what the next login starts, not what runs now: this program may itself
// be the service, and stopping that would end it before it has answered.
func setAutostart(on bool) error {
	if !on {
		_ = proc.Command("systemctl", "--user", "disable", "lendspare.service").Run()
		if err := os.Remove(unitPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		_ = proc.Command("systemctl", "--user", "daemon-reload").Run()
		return nil
	}
	path := installSelf()
	if path == "" {
		return errors.New(i18n.T("status.error.noProgramPath"))
	}
	if err := os.MkdirAll(filepath.Dir(unitPath()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath(), []byte(unitContent(path)), 0o644); err != nil {
		return err
	}
	_ = proc.Command("systemctl", "--user", "daemon-reload").Run()
	if out, err := proc.Command("systemctl", "--user", "enable", "lendspare.service").CombinedOutput(); err != nil {
		_ = os.Remove(unitPath()) // without systemd for this user nothing would ever start it
		log.Printf("[lendspare] start at login: systemctl: %v %s", err, truncate(string(out), 300))
		return errors.New(i18n.T("status.error.autostartUnsupported"))
	}
	return nil
}

// stopsAtLogout: systemd ends this account's services with its last session, and starts them
// only at a login, unless lingering is on for it.
func stopsAtLogout() bool {
	u, err := user.Current()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(lingerDir, u.Username))
	return errors.Is(err, fs.ErrNotExist)
}

var lingerDir = "/var/lib/systemd/linger"

// autostartNote is what a person in a terminal still has to do after `lendspare autostart on`.
func autostartNote() string {
	note := "It starts by itself at your next login. To start it now, stop the one running in a terminal, then:\n    systemctl --user start lendspare\n" +
		"Its messages: journalctl --user -u lendspare\n"
	if stopsAtLogout() {
		note += "On this computer your programs end when you log out, and start only once you log in. To keep LendSpare\n" +
			"running without that, after a restart too (a server):\n    loginctl enable-linger     (with sudo, and your user name, if it is refused)\n"
	}
	return note
}
