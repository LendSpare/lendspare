//go:build darwin

package i18n

import (
	"context"
	"os/exec"
	"regexp"
	"time"
)

var appleLangRe = regexp.MustCompile(`[A-Za-z]{2,3}(?:[-_][A-Za-z0-9]+)*`)

// systemLanguages: the locale variables (set in a terminal), then the macOS preferred
// languages - an app started from the Dock or at login has no LANG.
func systemLanguages() []string {
	out := envLanguages()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "defaults", "read", "-g", "AppleLanguages").Output()
	if err == nil {
		out = append(out, parseAppleLanguages(string(raw))...)
	}
	return out
}

// parseAppleLanguages reads `defaults read -g AppleLanguages`: ( "uk-UA", "en-US" ).
func parseAppleLanguages(s string) []string { return appleLangRe.FindAllString(s, -1) }
