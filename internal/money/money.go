// Package money parses the amounts typed by the users and the assistants.
// Amounts are integer cents, in EUR.
package money

import (
	"strconv"
	"strings"
)

// Parse parses an amount in euros, such as "25", "25,5", "25.50" or
// "25," (as the keypad leaves it), into cents. Thousands separators are
// refused: "1.234,50" is not an amount.
func Parse(s string) (int64, bool) {
	s = strings.NewReplacer(" ", "", " ", "", " ", "", "€", "").Replace(s)
	whole, frac, _ := strings.Cut(strings.Replace(s, ",", ".", 1), ".")
	if whole == "" && frac == "" || len(frac) > 2 || len(whole) > 9 {
		return 0, false
	}
	for _, part := range []string{whole, frac} {
		for _, r := range part {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
	}
	units, _ := strconv.ParseInt("0"+whole, 10, 64)
	cents, _ := strconv.ParseInt((frac + "00")[:2], 10, 64)
	return units*100 + cents, true
}

// ParsePercent parses a percentage with at most one decimal, such as "8",
// "7,5" or "7.5 %", into thousandths: 75 for 7.5 %.
func ParsePercent(s string) (int64, bool) {
	s = strings.NewReplacer(" ", "", " ", "", " ", "", "%", "").Replace(s)
	whole, frac, _ := strings.Cut(strings.Replace(s, ",", ".", 1), ".")
	if whole == "" && frac == "" || len(frac) > 1 || len(whole) > 3 {
		return 0, false
	}
	for _, part := range []string{whole, frac} {
		for _, r := range part {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
	}
	units, _ := strconv.ParseInt("0"+whole, 10, 64)
	tenths, _ := strconv.ParseInt("0"+frac, 10, 64)
	return units*10 + tenths, true
}
