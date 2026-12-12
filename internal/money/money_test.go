package money

import "testing"

func TestParse(t *testing.T) {
	for s, want := range map[string]int64{
		"25": 2500, "25,5": 2550, "25.50": 2550, " 1 234,56 € ": 123456, "0,05": 5, ",5": 50, "0": 0,
		"12,": 1200, "12.": 1200,
	} {
		if got, ok := Parse(s); !ok || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", s, got, ok, want)
		}
	}
	for _, s := range []string{"", ",", ".", "abc", "1,234", "1.2.3", "-5", "1e3", "9999999999", "1.234,50", "1,234.50"} {
		if got, ok := Parse(s); ok {
			t.Errorf("Parse(%q) = %d, want an error", s, got)
		}
	}
}
