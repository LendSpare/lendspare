package app

import (
	"strings"
	"testing"
)

func TestSettingsPageCarriesItsTexts(t *testing.T) {
	page := (&settingsServer{}).page()
	if !strings.Contains(page, `<html lang="en">`) || strings.Contains(page, "/*I18N*/") {
		t.Fatal("the page has no language or no texts")
	}
	if !strings.Contains(page, `"core.language.label":"Language"`) {
		t.Fatal("the English texts are not in the page")
	}
}

func TestLanguageChoiceIsKeptAndChecked(t *testing.T) {
	p := newFakeProvider(t, "a")
	m := newTestManager(t, p.origin())
	if err := m.setLanguage("xx"); err == nil {
		t.Fatal("an unknown language was accepted")
	}
	if err := m.setLanguage("cs"); err != nil || m.language() != "cs" {
		t.Fatalf("cs: %v %q", err, m.language())
	}
	if err := m.setLanguage(""); err != nil || m.language() != "" {
		t.Fatalf("back to the system's: %v", err)
	}
}
