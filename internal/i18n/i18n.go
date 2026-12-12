// Package i18n holds the message catalogs of the interface (French and
// English) and picks the language of a request.
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Default is the language used when neither the user nor the browser asks
// for a supported one.
const Default = "fr"

//go:embed locales/*.json
var locales embed.FS

// Locale is the catalog of one language.
type Locale struct {
	lang     string
	messages map[string]string
}

// Lang is the BCP 47 tag of the locale, for the lang attribute of pages.
func (l *Locale) Lang() string { return l.lang }

// T returns the message of key, formatted with fmt.Sprintf when args are
// given. A missing key returns the key itself, so that it shows in the page.
func (l *Locale) T(key string, args ...any) string {
	msg, ok := l.messages[key]
	if !ok {
		return key
	}
	if len(args) > 0 {
		return fmt.Sprintf(msg, args...)
	}
	return msg
}

// N returns the message of key for the count n, formatted with n and args:
// key.one for the singular, key.other for the plural.
func (l *Locale) N(key string, n int, args ...any) string {
	form := ".other"
	// French puts 0 in the singular, English in the plural.
	if n == 1 || (n == 0 && l.lang == "fr") {
		form = ".one"
	}
	return l.T(key+form, append([]any{n}, args...)...)
}

// Date formats the day of t with the layout of the format.date message.
func (l *Locale) Date(t time.Time) string {
	return t.Format(l.T("format.date"))
}

// Money formats an amount in cents with the separators of the
// format.decimal and format.thousands messages, in the format.money
// message: "1 234,50 €" in French, "€1,234.50" in English. A negative
// amount starts with a minus sign.
func (l *Locale) Money(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "−", -cents
	}
	return sign + fmt.Sprintf(l.T("format.money"), l.number(cents/100)+l.T("format.decimal")+fmt.Sprintf("%02d", cents%100))
}

// Percent formats thousandths as a percentage with at most one decimal,
// in the format.percent message: 85 is "8,5 %" in French, "8.5%" in
// English, 50 is "5 %". A negative value starts with a minus sign.
func (l *Locale) Percent(milli int64) string {
	sign := ""
	if milli < 0 {
		sign, milli = "−", -milli
	}
	n := l.number(milli / 10)
	if milli%10 != 0 {
		n += l.T("format.decimal") + strconv.FormatInt(milli%10, 10)
	}
	return sign + fmt.Sprintf(l.T("format.percent"), n)
}

// Size formats a file size in bytes with the format.size.kb message below
// a megabyte, rounded up, else format.size.mb with one decimal: 2048 is
// "2 ko" in French, 1572864 is "1,5 Mo".
func (l *Locale) Size(bytes int64) string {
	const kb, mb = 1 << 10, 1 << 20
	if bytes < mb {
		return fmt.Sprintf(l.T("format.size.kb"), l.number((bytes+kb-1)/kb))
	}
	tenths := (bytes*10 + mb/2) / mb
	return fmt.Sprintf(l.T("format.size.mb"), l.number(tenths/10)+l.T("format.decimal")+strconv.FormatInt(tenths%10, 10))
}

// number formats a non-negative integer with the format.thousands
// separator.
func (l *Locale) number(n int64) string {
	s := strconv.FormatInt(n, 10)
	sep := l.T("format.thousands")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteString(sep)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Has reports whether the catalog has key.
func (l *Locale) Has(key string) bool {
	_, ok := l.messages[key]
	return ok
}

// Keys returns the sorted keys of the catalog.
func (l *Locale) Keys() []string {
	return slices.Sorted(maps.Keys(l.messages))
}

// Bundle holds every catalog.
type Bundle struct {
	locales map[string]*Locale
}

// Load reads the embedded catalogs, locales/<lang>.json: flat JSON objects
// from message key to text.
func Load() (*Bundle, error) {
	return load(locales, "locales")
}

func load(fsys fs.FS, dir string) (*Bundle, error) {
	files, err := fs.Glob(fsys, path.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	b := &Bundle{locales: map[string]*Locale{}}
	for _, file := range files {
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		var messages map[string]string
		if err := json.Unmarshal(data, &messages); err != nil {
			return nil, fmt.Errorf("catalog %s: %w", file, err)
		}
		lang := strings.TrimSuffix(path.Base(file), ".json")
		b.locales[lang] = &Locale{lang: lang, messages: messages}
	}
	if _, ok := b.locales[Default]; !ok {
		return nil, fmt.Errorf("no catalog for the default language %q", Default)
	}
	return b, nil
}

// Langs returns the sorted tags of the supported languages.
func (b *Bundle) Langs() []string {
	return slices.Sorted(maps.Keys(b.locales))
}

// Locale returns the catalog of lang, or nil when it is not supported.
func (b *Bundle) Locale(lang string) *Locale {
	return b.locales[lang]
}

// Match picks the locale of a request: the user's own setting when it is
// supported, then the first supported language of the Accept-Language
// header, then Default.
func (b *Bundle) Match(userLocale, acceptLanguage string) *Locale {
	if l, ok := b.locales[base(userLocale)]; ok {
		return l
	}
	for _, tag := range parseAcceptLanguage(acceptLanguage) {
		if l, ok := b.locales[base(tag)]; ok {
			return l
		}
	}
	return b.locales[Default]
}

// base returns the lowercase primary language subtag: "fr" for "fr-CA".
func base(tag string) string {
	tag, _, _ = strings.Cut(strings.TrimSpace(tag), "-")
	return strings.ToLower(tag)
}

// parseAcceptLanguage returns the language tags of an Accept-Language header
// by decreasing quality, without the refused ones (q=0) and the wildcard.
func parseAcceptLanguage(header string) []string {
	type weighted struct {
		tag string
		q   float64
	}
	var tags []weighted
	for part := range strings.SplitSeq(header, ",") {
		tag, params, _ := strings.Cut(part, ";")
		tag = strings.TrimSpace(tag)
		if tag == "" || tag == "*" {
			continue
		}
		q := 1.0
		for param := range strings.SplitSeq(params, ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(param), "=")
			if strings.TrimSpace(name) != "q" {
				continue
			}
			v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || v < 0 || v > 1 {
				v = 0
			}
			q = v
		}
		if q > 0 {
			tags = append(tags, weighted{tag, q})
		}
	}
	// Stable: equal qualities keep the order of the header.
	slices.SortStableFunc(tags, func(a, b weighted) int {
		switch {
		case a.q > b.q:
			return -1
		case a.q < b.q:
			return 1
		}
		return 0
	})
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = t.tag
	}
	return out
}
