//go:build darwin

package app

import (
	"strings"

	"github.com/LendSpare/lendspare/internal/i18n"
	"github.com/LendSpare/lendspare/internal/proc"
)

// pickFolder shows the macOS folder chooser.
func pickFolder() (string, error) {
	out, err := proc.Command("osascript", "-e", `POSIX path of (choose folder with prompt "`+
		strings.NewReplacer(`\`, `\`, `"`, `\"`).Replace(i18n.T("folders.pickerPrompt"))+`")`).Output()
	if err != nil {
		if strings.Contains(err.Error(), "exit status 1") {
			return "", nil // cancelled
		}
		return "", errT("folders.chooserFailed")
	}
	return strings.TrimRight(strings.TrimSpace(string(out)), "/"), nil
}

// openPrivacySettings opens Privacy & Security at Files and Folders (or Full Disk Access),
// where the person lets this program into Desktop, Documents, Downloads or a disk.
func openPrivacySettings(pane string) error {
	anchor := "Privacy_FilesAndFolders"
	if pane == "full" {
		anchor = "Privacy_AllFiles"
	}
	return proc.Command("open", "x-apple.systempreferences:com.apple.preference.security?"+anchor).Start()
}
