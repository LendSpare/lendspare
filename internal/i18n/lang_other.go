//go:build !windows && !darwin

package i18n

func systemLanguages() []string { return envLanguages() }
