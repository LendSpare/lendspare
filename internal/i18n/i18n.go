// Package i18n holds the words LendSpare shows people, in the languages lendspare.com offers.
//
// Catalogs are flat JSON objects in locales/<lang>/*.json, merged per language; English is the
// source and the fallback for a missing key. Placeholders are named: "{host}". A plural text
// has one key per form, "<key>.one", "<key>.few", "<key>.many", "<key>.other", with the forms
// its language needs (pluralForm); N fills "{n}". The command line and the log stay English
// where they do not share a text with the tray or the settings page.
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

//go:embed locales
var localeFS embed.FS

// Lang is a language offered on the settings page, named in itself.
type Lang struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Supported lists the languages, English first.
var Supported = []Lang{
	{"en", "English"}, {"cs", "Čeština"}, {"de", "Deutsch"}, {"es", "Español"}, {"fr", "Français"},
	{"it", "Italiano"}, {"pl", "Polski"}, {"sk", "Slovenčina"}, {"uk", "Українська"},
}

func supported(code string) bool {
	for _, l := range Supported {
		if l.Code == code {
			return true
		}
	}
	return false
}

var catalogs = sync.OnceValue(func() map[string]map[string]string {
	out := map[string]map[string]string{}
	_ = fs.WalkDir(localeFS, "locales", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".json" {
			return err
		}
		lang := path.Base(path.Dir(p))
		raw, err := localeFS.ReadFile(p)
		if err != nil {
			return err
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			panic(fmt.Sprintf("i18n: %s: %v", p, err)) // embedded at build time; the tests parse every file
		}
		if out[lang] == nil {
			out[lang] = map[string]string{}
		}
		for k, v := range m {
			out[lang][k] = v
		}
		return nil
	})
	return out
})

var current atomic.Value // string: the resolved language

// SetLanguage chooses the language: pref when it is a supported code, otherwise the system's
// (LENDSPARE_LANG, then the operating system's language), otherwise English. It returns the choice.
func SetLanguage(pref string) string {
	l := resolve(pref)
	current.Store(l)
	return l
}

// Language is the language in use.
func Language() string {
	if l, ok := current.Load().(string); ok {
		return l
	}
	return SetLanguage("")
}

func resolve(pref string) string {
	if l := Normalize(pref); l != "" {
		return l
	}
	if l := Normalize(os.Getenv("LENDSPARE_LANG")); l != "" {
		return l
	}
	for _, tag := range systemLanguages() {
		if l := Normalize(tag); l != "" {
			return l
		}
	}
	return "en"
}

// SystemLanguage is the language the system asks for, ignoring the person's choice.
func SystemLanguage() string { return resolve("") }

// Name is a language's name in itself ("Čeština"), or the code.
func Name(code string) string {
	for _, l := range Supported {
		if l.Code == code {
			return l.Name
		}
	}
	return code
}

// Normalize turns a tag such as "cs-CZ", "de_AT.UTF-8" or "uk" into a supported code, or "".
func Normalize(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if i := strings.IndexAny(tag, "-_.@"); i >= 0 {
		tag = tag[:i]
	}
	if supported(tag) {
		return tag
	}
	return ""
}

// T is the text for key in the current language, with {name} placeholders filled from the
// name, value pairs in kv.
func T(key string, kv ...any) string { return TIn(Language(), key, kv...) }

// N is T for a count: the plural form of the language for n, with {n} filled.
func N(key string, n int, kv ...any) string { return NIn(Language(), key, n, kv...) }

// TIn is T in a given language.
func TIn(lang, key string, kv ...any) string { return fill(lookup(lang, key), kv) }

// NIn is N in a given language.
func NIn(lang, key string, n int, kv ...any) string {
	kv = append([]any{"n", n}, kv...)
	if s, ok := catalogs()[lang][key+"."+PluralForm(lang, n)]; ok {
		return fill(s, kv)
	}
	if s, ok := catalogs()[lang][key+".other"]; ok {
		return fill(s, kv)
	}
	enForm := "other"
	if n == 1 {
		enForm = "one"
	}
	return fill(lookup("en", key+"."+enForm), kv)
}

func lookup(lang, key string) string {
	if s, ok := catalogs()[lang][key]; ok {
		return s
	}
	if s, ok := catalogs()["en"][key]; ok {
		return s
	}
	return key // visible, and the tests refuse a key that is not in English
}

var placeholderRe = regexp.MustCompile(`\{([a-zA-Z][a-zA-Z0-9]*)\}`)

func fill(s string, kv []any) string {
	if len(kv) < 2 {
		return s
	}
	vals := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		vals[fmt.Sprint(kv[i])] = fmt.Sprint(kv[i+1])
	}
	return placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := vals[m[1:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// Messages is every text of lang, English filling the gaps: what the settings page gets.
func Messages(lang string) map[string]string {
	out := map[string]string{}
	for k, v := range catalogs()["en"] {
		out[k] = v
	}
	if lang != "en" {
		for k, v := range catalogs()[lang] {
			out[k] = v
		}
	}
	return out
}

// PluralForm is the CLDR plural category of n in lang (integers only). The settings page has
// the same rules in JavaScript (pluralForm in settings.html).
func PluralForm(lang string, n int) string {
	if n < 0 {
		n = -n
	}
	m10, m100 := n%10, n%100
	switch lang {
	case "cs", "sk":
		switch {
		case n == 1:
			return "one"
		case n >= 2 && n <= 4:
			return "few"
		}
		return "other"
	case "pl":
		switch {
		case n == 1:
			return "one"
		case m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14):
			return "few"
		}
		return "many"
	case "uk":
		switch {
		case m10 == 1 && m100 != 11:
			return "one"
		case m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14):
			return "few"
		}
		return "many"
	case "fr":
		if n == 0 || n == 1 {
			return "one"
		}
		return "other"
	}
	if n == 1 {
		return "one"
	}
	return "other"
}

// PluralForms are the categories a translation of a plural text must have in lang.
func PluralForms(lang string) []string {
	switch lang {
	case "cs", "sk":
		return []string{"one", "few", "other"}
	case "pl", "uk":
		return []string{"one", "few", "many"}
	}
	return []string{"one", "other"}
}
