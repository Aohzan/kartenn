package i18n

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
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
			// The thousands separator of French is a narrow no-break space.
			if strings.TrimSpace(msg) == "" && key != "format.thousands" {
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
	if got := l.T("layout.version", "v1.2.3"); got != "Kartenn v1.2.3" {
		t.Errorf("T with an argument = %q", got)
	}
	if got := l.T("no.such.key"); got != "no.such.key" {
		t.Errorf("missing key = %q, want the key itself", got)
	}
	if !l.Has("login.title") || l.Has("no.such.key") {
		t.Error("Has")
	}
}

// TestPluralsTakeTheCount checks that the forms of a plural message, which
// N formats with the count first, use it.
func TestPluralsTakeTheCount(t *testing.T) {
	b := bundle(t)
	for _, lang := range b.Langs() {
		l := b.Locale(lang)
		for _, key := range l.Keys() {
			if !strings.HasSuffix(key, ".one") && !strings.HasSuffix(key, ".other") {
				continue
			}
			if v := verbs(l.T(key)); len(v) == 0 || v[0] != "%d" {
				t.Errorf("%s: %s must start its verbs with %%d, has %v", lang, key, v)
			}
		}
	}
}

func TestN(t *testing.T) {
	b := bundle(t)
	for _, tt := range []struct {
		lang string
		n    int
		want string
	}{
		{"fr", 0, "0 membre"},
		{"fr", 1, "1 membre"},
		{"fr", 2, "2 membres"},
		{"en", 0, "0 members"},
		{"en", 1, "1 member"},
		{"en", 3, "3 members"},
	} {
		if got := b.Locale(tt.lang).N("wallets.members", tt.n); got != tt.want {
			t.Errorf("%s N(%d) = %q, want %q", tt.lang, tt.n, got, tt.want)
		}
	}
}

func TestDate(t *testing.T) {
	b := bundle(t)
	day := time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)
	if got := b.Locale("fr").Date(day); got != "08/12/2026" {
		t.Errorf("fr date = %q", got)
	}
	if got := b.Locale("en").Date(day); got != "8 Dec 2026" {
		t.Errorf("en date = %q", got)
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

func TestMoney(t *testing.T) {
	b := bundle(t)
	fr, en := b.Locale("fr"), b.Locale("en")
	for cents, want := range map[int64][2]string{
		0:         {"0,00\u00a0€", "€0.00"},
		5:         {"0,05\u00a0€", "€0.05"},
		3240:      {"32,40\u00a0€", "€32.40"},
		100000:    {"1\u202f000,00\u00a0€", "€1,000.00"},
		123456789: {"1\u202f234\u202f567,89\u00a0€", "€1,234,567.89"},
		-1760:     {"−17,60\u00a0€", "−€17.60"},
	} {
		if got := fr.Money(cents); got != want[0] {
			t.Errorf("fr Money(%d) = %q, want %q", cents, got, want[0])
		}
		if got := en.Money(cents); got != want[1] {
			t.Errorf("en Money(%d) = %q, want %q", cents, got, want[1])
		}
	}
}

func TestPercent(t *testing.T) {
	b := bundle(t)
	fr, en := b.Locale("fr"), b.Locale("en")
	for milli, want := range map[int64][2]string{
		0:   {"0\u00a0%", "0%"},
		50:  {"5\u00a0%", "5%"},
		85:  {"8,5\u00a0%", "8.5%"},
		-20: {"−2\u00a0%", "−2%"},
	} {
		if got := fr.Percent(milli); got != want[0] {
			t.Errorf("fr Percent(%d) = %q, want %q", milli, got, want[0])
		}
		if got := en.Percent(milli); got != want[1] {
			t.Errorf("en Percent(%d) = %q, want %q", milli, got, want[1])
		}
	}
}

func TestSize(t *testing.T) {
	b := bundle(t)
	fr, en := b.Locale("fr"), b.Locale("en")
	for _, tc := range []struct {
		bytes  int64
		fr, en string
	}{
		{1, "1\u00a0ko", "1 KB"},
		{2048, "2\u00a0ko", "2 KB"},
		{2049, "3\u00a0ko", "3 KB"},
		{1 << 20, "1,0\u00a0Mo", "1.0 MB"},
		{1572864, "1,5\u00a0Mo", "1.5 MB"},
		{10 << 20, "10,0\u00a0Mo", "10.0 MB"},
	} {
		if got := fr.Size(tc.bytes); got != tc.fr {
			t.Errorf("fr Size(%d) = %q, want %q", tc.bytes, got, tc.fr)
		}
		if got := en.Size(tc.bytes); got != tc.en {
			t.Errorf("en Size(%d) = %q, want %q", tc.bytes, got, tc.en)
		}
	}
}
