package i18n

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	keyRe = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*(\.[a-zA-Z0-9_-]+)+$`)
	tagRe = regexp.MustCompile(`</?[a-zA-Z][a-zA-Z0-9]*`)
)

func placeholders(s string) []string {
	var out []string
	for _, m := range placeholderRe.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	sort.Strings(out)
	return dedupe(out)
}

func dedupe(in []string) []string {
	out := in[:0]
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}

func tags(s string) string {
	t := tagRe.FindAllString(s, -1)
	sort.Strings(t)
	return strings.Join(t, " ")
}

func without(list []string, drop string) string {
	var out []string
	for _, v := range list {
		if v != drop {
			out = append(out, v)
		}
	}
	return strings.Join(out, ",")
}

// pluralBases are the English keys written as "<base>.one" + "<base>.other".
func pluralBases(en map[string]string) map[string]bool {
	out := map[string]bool{}
	for k := range en {
		if base, ok := strings.CutSuffix(k, ".other"); ok {
			if _, one := en[base+".one"]; one {
				out[base] = true
			}
		}
	}
	return out
}

func pluralSuffix(k string) (base, form string) {
	i := strings.LastIndex(k, ".")
	return k[:i], k[i+1:]
}

func TestEveryFileParsesAndKeysAreNamedWell(t *testing.T) {
	err := fs.WalkDir(localeFS, "locales", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := localeFS.ReadFile(p)
		if err != nil {
			return err
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Errorf("%s: %v", p, err)
			return nil
		}
		if !supported(path.Base(path.Dir(p))) {
			t.Errorf("%s: not a supported language", p)
		}
		for k, v := range m {
			if !keyRe.MatchString(k) {
				t.Errorf("%s: key %q", p, k)
			}
			if strings.TrimSpace(v) == "" {
				t.Errorf("%s: %s is empty", p, k)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEveryLanguageHasACatalog(t *testing.T) {
	for _, l := range Supported {
		if len(catalogs()[l.Code]) == 0 {
			t.Errorf("no texts for %s (%s)", l.Code, l.Name)
		}
	}
}

// A translation has every English text, no other, with the same placeholders and markup; a
// plural text has exactly the forms its language needs.
func TestTranslationsMatchEnglish(t *testing.T) {
	en := catalogs()["en"]
	plural := pluralBases(en)
	for lang, cat := range catalogs() {
		if lang == "en" {
			continue
		}
		forms := map[string]bool{}
		for _, f := range PluralForms(lang) {
			forms[f] = true
		}
		for k, v := range cat {
			if base, form := pluralSuffix(k); plural[base] {
				if !forms[form] {
					t.Errorf("%s: %s: %s has no %q form", lang, k, lang, form)
					continue
				}
				if got, want := without(placeholders(v), "n"), without(placeholders(en[base+".other"]), "n"); got != want {
					t.Errorf("%s: %s: placeholders {%s}, English has {%s}", lang, k, got, want)
				}
				if tags(v) != tags(en[base+".other"]) {
					t.Errorf("%s: %s: markup %q, English %q", lang, k, tags(v), tags(en[base+".other"]))
				}
				continue
			}
			ev, ok := en[k]
			if !ok {
				t.Errorf("%s: %s is not in English", lang, k)
				continue
			}
			if got, want := strings.Join(placeholders(v), ","), strings.Join(placeholders(ev), ","); got != want {
				t.Errorf("%s: %s: placeholders {%s}, English has {%s}", lang, k, got, want)
			}
			if tags(v) != tags(ev) {
				t.Errorf("%s: %s: markup %q, English %q", lang, k, tags(v), tags(ev))
			}
		}
		for k := range en {
			if base, _ := pluralSuffix(k); plural[base] {
				continue
			}
			if _, ok := cat[k]; !ok {
				t.Errorf("%s: missing %s", lang, k)
			}
		}
		for base := range plural {
			for f := range forms {
				if _, ok := cat[base+"."+f]; !ok {
					t.Errorf("%s: missing %s.%s", lang, base, f)
				}
			}
		}
	}
}

var (
	pageKeyRe = regexp.MustCompile(`data-i18n(?:-html|-placeholder|-title|-aria-label)?="([^"]+)"|\bt\('([^']+)'|\btn\('([^']+)'`)
	goKeyRe   = regexp.MustCompile(`i18n\.(?:T|N)\("([^"]+)"|i18n\.(?:TIn|NIn)\([^,]+, "([^"]+)"`)
)

// Every key the settings page and the Go code name is in English (a key built at run time,
// ending in ".", is left to the code that builds it).
func TestEveryUsedKeyExists(t *testing.T) {
	en := catalogs()["en"]
	check := func(where, key string, plural bool) {
		if key == "" || strings.HasSuffix(key, ".") {
			return
		}
		if plural {
			if en[key+".one"] == "" || en[key+".other"] == "" {
				t.Errorf("%s: plural %q needs %s.one and %s.other in English", where, key, key, key)
			}
			return
		}
		if _, ok := en[key]; !ok {
			t.Errorf("%s: %q is not in English", where, key)
		}
	}
	page, err := os.ReadFile("../app/settings.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range pageKeyRe.FindAllStringSubmatch(string(page), -1) {
		check("settings.html", m[1]+m[2], false)
		check("settings.html", m[3], true)
	}
	for _, dir := range []string{"../app", "../engine"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range regexp.MustCompile(`i18n\.(T|N|TIn|NIn)\(`).FindAllStringIndex(string(src), -1) {
				line := string(src[m[0]:min(len(src), m[0]+300)])
				if sm := goKeyRe.FindStringSubmatch(line); sm != nil {
					check(filepath.Base(f), sm[1]+sm[2], strings.HasPrefix(line, "i18n.N"))
				}
			}
		}
	}
}

func TestPluralForms(t *testing.T) {
	cases := map[string]map[int]string{
		"en": {0: "other", 1: "one", 2: "other", 21: "other"},
		"fr": {0: "one", 1: "one", 2: "other"},
		"cs": {1: "one", 2: "few", 4: "few", 5: "other", 22: "other"},
		"pl": {1: "one", 2: "few", 5: "many", 12: "many", 22: "few", 25: "many", 112: "many"},
		"uk": {1: "one", 11: "many", 21: "one", 3: "few", 13: "many", 23: "few", 0: "many"},
	}
	for lang, m := range cases {
		for n, want := range m {
			if got := PluralForm(lang, n); got != want {
				t.Errorf("%s %d: %s, want %s", lang, n, got, want)
			}
		}
	}
}

func TestNormalizeAndResolve(t *testing.T) {
	for in, want := range map[string]string{"cs-CZ": "cs", "de_AT.UTF-8": "de", "UK": "uk", "pt-BR": "", "": "", "en-US@x": "en"} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("LENDSPARE_LANG", "pl")
	if got := resolve(""); got != "pl" {
		t.Errorf("LENDSPARE_LANG: %s", got)
	}
	if got := resolve("sk"); got != "sk" {
		t.Errorf("a choice beats the system: %s", got)
	}
	if got := resolve("xx"); got != "pl" {
		t.Errorf("an unknown choice follows the system: %s", got)
	}
}

func TestFillAndFallbacks(t *testing.T) {
	if got := fill("Connect to {host} ({host}), {missing}", []any{"host", "lendspare.com"}); got != "Connect to lendspare.com (lendspare.com), {missing}" {
		t.Error(got)
	}
	if got := TIn("cs", "no.such.key"); got != "no.such.key" {
		t.Error(got)
	}
	en := catalogs()["en"]
	for k, v := range en {
		if TIn("xx", k) != v {
			t.Errorf("an unknown language falls back to English: %s", k)
		}
		break
	}
	if TIn("cs", "core.language.label") == "" {
		t.Error("empty")
	}
}
