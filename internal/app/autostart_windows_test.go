//go:build windows

package app

import (
	"path/filepath"
	"testing"
)

// The registry layer of "Start with Windows", on a value name of its own so a developer's
// real autostart entry is never touched.
func TestRunValueRoundTrip(t *testing.T) {
	const name = "LendSpareTest"
	deleteRunValue(name)
	defer deleteRunValue(name)

	if hasRunValue(name) {
		t.Fatal("value present before it was written")
	}
	if err := writeRunValue(name, `"C:\Some Dir\lendspare.exe"`); err != nil {
		t.Fatal(err)
	}
	if !hasRunValue(name) {
		t.Fatal("value missing after write")
	}
	deleteRunValue(name)
	if hasRunValue(name) {
		t.Fatal("value still present after delete")
	}
}

func TestMakeIconReturnsAHandle(t *testing.T) {
	if makeIcon(trayIconRGBA(levelIdle)) == 0 {
		t.Fatal("CreateIconIndirect failed")
	}
}

func TestInstalledPathIsPerUser(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\x\AppData\Local`)
	if got := installedPath(); got != `C:\Users\x\AppData\Local\LendSpare\lendspare.exe` {
		t.Errorf("installedPath = %s", got)
	}
}

// The real registry of this machine: whatever it holds, reading it must not fail or hang.
func TestTrayIconVisibilityReadsTheRegistry(t *testing.T) {
	visible, known := trayIconVisible()
	t.Logf("visible=%v known=%v", visible, known)
}

func TestTrayPathsWithAKnownFolderID(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\x\AppData\Local`)
	for in, want := range map[string]string{
		`{F1B32785-6FBA-4FCF-9D55-7B8E7F157091}\LendSpare\lendspare.exe`: `C:\Users\x\AppData\Local\LendSpare\lendspare.exe`,
		`{f1b32785-6fba-4fcf-9d55-7b8e7f157091}\LendSpare\lendspare.exe`: `C:\Users\x\AppData\Local\LendSpare\lendspare.exe`,
		`C:\Users\x\Downloads\lendspare-windows.exe`:                     `C:\Users\x\Downloads\lendspare-windows.exe`,
		`{00000000-0000-0000-0000-000000000000}\x.exe`:                   `{00000000-0000-0000-0000-000000000000}\x.exe`,
	} {
		if got := expandKnownFolder(in); got != want {
			t.Errorf("%s: got %s", in, got)
		}
	}
}

// On a machine that ran a LendSpare build from the repository's dist/ folder, its entry is
// found; elsewhere this only logs.
func TestTrayIconVisibilityFindsAnEntry(t *testing.T) {
	exe, _ := filepath.Abs(filepath.Join("..", "..", "dist", "lendspare-windows.exe"))
	visible, known := trayIconVisibleFor(exe)
	t.Logf("%s: visible=%v known=%v", exe, visible, known)
}
