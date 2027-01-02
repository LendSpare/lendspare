//go:build linux

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSystemctl writes down what it was asked and answers with the exit code.
func fakeSystemctl(t *testing.T, code string) (calls func() string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	bin := t.TempDir()
	out := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho \"$@\" >> '"+out+"'\nexit "+code+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return func() string { b, _ := os.ReadFile(out); return string(b) }
}

func TestAutostartOnAndOff(t *testing.T) {
	calls := fakeSystemctl(t, "0")
	t.Setenv("LENDSPARE_CONFIG_DIR", "/srv/my conf 5%")
	if err := setAutostart(true); err != nil {
		t.Fatal(err)
	}
	unit, _ := os.ReadFile(unitPath())
	for _, want := range []string{`ExecStart="` + installedPath() + `"`, `Environment="LENDSPARE_CONFIG_DIR=/srv/my conf 5%%"`} {
		if !strings.Contains(string(unit), want+"\n") {
			t.Errorf("no %s in\n%s", want, unit)
		}
	}
	if fi, err := os.Stat(installedPath()); err != nil || fi.Mode().Perm() != 0o755 || !autostartEnabled() {
		t.Fatalf("installed: %v %v", fi, err)
	}
	if err := setAutostart(false); err != nil || autostartEnabled() {
		t.Fatalf("off: %v", err)
	}
	// This program may be the service: switching the start off must not stop it.
	if c := calls(); strings.Contains(c, "--now") || strings.Contains(c, "stop") || !strings.Contains(c, "--user disable lendspare.service") {
		t.Fatalf("systemctl: %s", c)
	}
}

func TestAutostartWithoutSystemdSaysSo(t *testing.T) {
	fakeSystemctl(t, "1")
	if err := setAutostart(true); err == nil || autostartEnabled() {
		t.Fatalf("on: %v, enabled %v", err, autostartEnabled())
	}
}

func TestTheInstalledCopyIsReplacedWhileItIsThere(t *testing.T) {
	fakeSystemctl(t, "0")
	_ = os.MkdirAll(filepath.Dir(installedPath()), 0o755)
	if err := os.WriteFile(installedPath(), []byte("old"), 0o555); err != nil {
		t.Fatal(err)
	}
	old, _ := os.Open(installedPath())
	defer old.Close()
	if got := installSelf(); got != installedPath() {
		t.Fatalf("installed as %s", got)
	}
	if fi, _ := os.Stat(installedPath()); fi.Size() < 1000 {
		t.Fatal("the old copy is still there")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(installedPath()), ".lendspare-*")); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestLingerNote(t *testing.T) {
	was := lingerDir
	defer func() { lingerDir = was }()
	lingerDir = t.TempDir()
	if !strings.Contains(autostartNote(), "enable-linger") {
		t.Fatal("no word about logging out")
	}
}
