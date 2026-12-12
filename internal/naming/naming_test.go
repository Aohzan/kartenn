package naming

import "testing"

func TestKey(t *testing.T) {
	for in, want := range map[string]string{
		"Ikea":                "ikea",
		"  Leroy \t MERLIN  ": "leroy merlin",
		"ÉCOLE":               "école",
		"École":              "école", // decomposed é
		"Galeries  Lafayette": "galeries lafayette",
	} {
		if got := Key(in); got != want {
			t.Errorf("Key(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultColor(t *testing.T) {
	if DefaultColor("Ikea") != DefaultColor(" ikea ") {
		t.Error("the color depends on the case or the spaces")
	}
}

func TestLogoHash(t *testing.T) {
	a, b := LogoHash([]byte("logo a")), LogoHash([]byte("logo b"))
	if len(a) != 16 || a == b || a != LogoHash([]byte("logo a")) {
		t.Errorf("LogoHash: %q, %q", a, b)
	}
}
