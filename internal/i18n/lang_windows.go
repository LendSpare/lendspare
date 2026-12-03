//go:build windows

package i18n

import "syscall"

var pGetUserDefaultUILanguage = syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage")

// primaryLang maps a LANGID's primary language (the low 10 bits) to its code.
var primaryLang = map[uintptr]string{0x05: "cs", 0x07: "de", 0x09: "en", 0x0a: "es", 0x0c: "fr", 0x10: "it",
	0x15: "pl", 0x1b: "sk", 0x22: "uk"}

// systemLanguages is the Windows display language. LANG is not read: Git Bash sets it for
// programs started from it, whatever the display language is.
func systemLanguages() []string {
	if pGetUserDefaultUILanguage.Find() != nil {
		return nil
	}
	id, _, _ := pGetUserDefaultUILanguage.Call()
	if code, ok := primaryLang[id&0x3ff]; ok {
		return []string{code}
	}
	return nil
}
