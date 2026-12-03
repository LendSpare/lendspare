//go:build !windows

package i18n

import (
	"os"
	"strings"
)

// envLanguages reads the POSIX locale variables in their order of precedence; LANGUAGE may
// list several, "uk:en".
func envLanguages() []string {
	var out []string
	if v := os.Getenv("LANGUAGE"); v != "" {
		out = append(out, strings.Split(v, ":")...)
	}
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" && v != "C" && v != "POSIX" {
			out = append(out, v)
		}
	}
	return out
}
