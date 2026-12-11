package i18n

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func bundle(t *testing.T) *Bundle {
	t.Helper()
	b, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return b
}

func TestCatalogsHaveTheSameKeys(t *testing.T) {
	b := bundle(t)
	if got := b.Langs(); !slices.Equal(got, []string{"en", "fr"}) {
		t.Fatalf("Langs = %v, want [en fr]", got)
	}
	ref := b.Locale(Default)
	for _, lang := range b.Langs() {
		l := b.Locale(lang)
		if !slices.Equal(l.Keys(), ref.Keys()) {
			t.Errorf("%s and %s catalogs have different keys:\n%v\n%v", lang, Default, l.Keys(), ref.Keys())
		}
		for _, key := range l.Keys() {
			msg := l.T(key)
			if strings.TrimSpace(msg) == "" {
				t.Errorf("%s: %s is empty", lang, key)
			}
			// The same verbs in the same order, so that the callers pass the
			// same arguments whatever the language.
			if got, want := verbs(msg), verbs(ref.T(key)); !slices.Equal(got, want) {
				t.Errorf("%s: %s has the verbs %v, %s has %v", lang, key, got, Default, want)
			}
		}
	}
}

// verbs returns the fmt verbs of a message, such as [%s %d].
func verbs(msg string) []string {
	var out []string
	for i := 0; i < len(msg)-1; i++ {
		if msg[i] != '%' {
			continue
		}
		if msg[i+1] == '%' {
			i++
			continue
		}
		out = append(out, msg[i:i+2])
		i++
	}
	return out
}

func TestT(t *testing.T) {
	l := bundle(t).Locale("en")
	if got := l.T("layout.version", "1.2.3"); got != "Version 1.2.3" {
		t.Errorf("T with an argument = %q", got)
	}
	if got := l.T("no.such.key"); got != "no.such.key" {
		t.Errorf("missing key = %q, want the key itself", got)
	}
	if !l.Has("login.title") || l.Has("no.such.key") {
		t.Error("Has")
	}
}

func TestMatch(t *testing.T) {
	b := bundle(t)
	tests := []struct {
		user, header, want string
	}{
		{"", "", "fr"},
		{"", "en-GB,en;q=0.9", "en"},
		{"", "de-DE, en;q=0.5, fr;q=0.8", "fr"},
		{"", "de, *;q=0.5", "fr"},
		{"", "EN-us", "en"},
		{"", "en;q=0, fr;q=0.1", "fr"},
		{"", "fr;q=0.5, en;q=0.5", "fr"},
		{"", "en;q=nope, fr;q=0.2", "fr"},
		{"", ";;, ,en", "en"},
		{"en", "fr", "en"},
		{"fr-CA", "en", "fr"},
		{"de", "en", "en"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s|%s", tt.user, tt.header), func(t *testing.T) {
			if got := b.Match(tt.user, tt.header).Lang(); got != tt.want {
				t.Errorf("Match(%q, %q) = %s, want %s", tt.user, tt.header, got, tt.want)
			}
		})
	}
}

func TestLoadErrors(t *testing.T) {
	tests := map[string]fstest.MapFS{
		"no default": {"locales/en.json": {Data: []byte(`{"a": "b"}`)}},
		"bad json":   {"locales/fr.json": {Data: []byte(`{"a": 1}`)}},
	}
	for name, fsys := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := load(fsys, "locales"); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}
