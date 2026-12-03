//go:build darwin

package app

import (
	"strings"

	"github.com/LendSpare/lendspare/internal/i18n"
	"github.com/LendSpare/lendspare/internal/proc"
)

// Desktop questions on macOS: an AppleScript dialog (any process may show one), gone after ten
// minutes; the question stays on the settings page.

func appleString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\`, `"`, `\"`).Replace(s) + `"`
}

func desktopDialog(title, text, kind string) string {
	later, deny, allow := i18n.T("dialog.decideLater"), i18n.T("dialog.deny"), i18n.T("dialog.allow")
	keep, replaceAll, replace := i18n.T("dialog.keepFile"), i18n.T("dialog.replaceAll"), i18n.T("dialog.replace")
	buttons := "{" + appleString(later) + ", " + appleString(deny) + ", " + appleString(allow) + "}"
	if kind == "conflict" {
		buttons = "{" + appleString(keep) + ", " + appleString(replaceAll) + ", " + appleString(replace) + "}"
	}
	script := "display dialog " + appleString(text) + " with title " + appleString(i18n.T("dialog.title", "title", title)) +
		" buttons " + buttons + " default button 1 with icon caution giving up after 600"
	out, err := proc.Command("osascript", "-e", script).Output()
	if err != nil {
		return ""
	}
	res := string(out)
	if strings.Contains(res, "gave up:true") {
		return ""
	}
	_, after, _ := strings.Cut(res, "button returned:")
	clicked, _, _ := strings.Cut(after, ", gave up:") // the button's name, in the language shown
	switch strings.TrimSpace(clicked) {
	case allow:
		return answerAllow
	case deny:
		return answerDeny
	case replaceAll:
		return answerReplaceAll
	case replace:
		return answerReplace
	case keep:
		return answerKeep
	}
	return ""
}

func notifyDesktop(title, text string) {
	_ = proc.Command("osascript", "-e", "display notification "+appleString(text)+" with title "+appleString(i18n.T("dialog.title", "title", title))).Run()
}
