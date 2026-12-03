package app

import (
	"os"
	"path"
	"runtime"
	"strings"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// Names this computer's filesystem cannot hold, said out loud instead of failing quietly
// (docs/features/29-computer-files.md). A site on Linux happily has `CON.txt`, `a:b.txt`,
// `report.` and both `Photo.jpg` and `photo.jpg`; on Windows the first three cannot be created
// and the last two are one file - writing the second would silently replace the first.

// caseInsensitiveFS: Windows and a default macOS volume treat Photo.jpg and photo.jpg as one.
var caseInsensitiveFS = runtime.GOOS != "linux"

// targetOS is whose naming rules apply (a variable so tests can play Windows on Linux).
var targetOS = runtime.GOOS

var windowsReserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true, "conin$": true, "conout$": true}

func init() {
	for _, p := range []string{"com", "lpt"} {
		for i := 0; i <= 9; i++ {
			windowsReserved[p+string(rune('0'+i))] = true
		}
		for _, sup := range []string{"¹", "²", "³"} {
			windowsReserved[p+sup] = true
		}
	}
}

// nameProblem says why `rel` cannot be written on an OS like `goos`, or "" when it can.
func nameProblem(rel, goos string) string {
	k, kv := nameProblemKey(rel, goos)
	if k == "" {
		return ""
	}
	return i18n.TIn("en", k, kv...)
}

// nameProblemKey is nameProblem as a catalog key and its values, "" when the name is fine.
func nameProblemKey(rel, goos string) (string, []any) {
	for _, part := range strings.Split(rel, "/") {
		if len(part) > 255 {
			return "activity.nameTooLong", []any{"name", clip(part)}
		}
		switch goos {
		case "windows":
			if strings.ContainsAny(part, `<>:"|?*`) || strings.IndexFunc(part, func(r rune) bool { return r < 0x20 }) >= 0 {
				return "activity.nameWinChars", []any{"name", clip(part)}
			}
			if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
				return "activity.nameDotSpace", []any{"name", clip(part)}
			}
			stem := strings.ToLower(strings.TrimRight(part, ". "))
			if i := strings.Index(stem, "."); i >= 0 {
				stem = stem[:i]
			}
			if windowsReserved[strings.TrimSpace(stem)] {
				return "activity.nameReserved", []any{"name", clip(part)}
			}
		case "darwin":
			if strings.Contains(part, ":") {
				return "activity.nameColon", []any{"name", clip(part)}
			}
		}
	}
	return "", nil
}

func clip(s string) string {
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return `"` + s + `"`
}

// caseTwin finds an entry in rel's folder whose name differs from rel's only in case - on a
// case-insensitive disk (Windows, a default macOS volume) that is the same file, and writing
// would replace a different one. Returns its real name, or "".
func caseTwin(root *os.Root, rel string) string {
	if !caseInsensitiveFS {
		return "" // case-sensitive: two names, two files
	}
	f, err := root.Open(osRel(path.Dir(rel)))
	if err != nil {
		return ""
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return ""
	}
	base := path.Base(rel)
	for _, n := range names {
		if n != base && strings.EqualFold(n, base) {
			return n
		}
	}
	return ""
}

// checkTargetName: everything that decides whether a name may be written here at all.
func checkTargetName(root *os.Root, rel string, share shareConfig) error {
	if k, kv := nameProblemKey(rel, targetOS); k != "" {
		return refuseT("name_not_allowed", k, kv...)
	}
	if twin := caseTwin(root, rel); twin != "" {
		e := refuseT("case_collision", "activity.caseCollision", "existing", clip(twin), "name", clip(path.Base(rel)))
		e.Extra = map[string]any{"existingName": twin}
		return e
	}
	return checkWritableName(rel, share)
}
