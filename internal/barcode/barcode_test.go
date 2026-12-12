package barcode

import (
	"bytes"
	"errors"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Made-up values, in the shapes of real cards.
var samples = map[Format]string{
	Code128:    "1234567890123456789",
	Code39:     "KARTENN-42",
	EAN13:      "4006381333931",
	EAN8:       "96385074",
	QR:         "1234567890123456",
	DataMatrix: "KARTENN 1234",
	PDF417:     "KARTENN 1234 5678",
	Aztec:      "KARTENN 1234",
}

func TestPNGIsBlackOnWhite(t *testing.T) {
	for f, value := range samples {
		data, err := PNG(f, value)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		b := img.Bounds()
		if b.Dx() < 100 || b.Dy() < 40 {
			t.Errorf("%s: %v is too small", f, b)
		}
		var black, white int
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				switch r, g, bl, _ := img.At(x, y).RGBA(); {
				case r == 0 && g == 0 && bl == 0:
					black++
				case r == 0xffff && g == 0xffff && bl == 0xffff:
					white++
				default:
					t.Fatalf("%s: pixel %d,%d is neither black nor white", f, x, y)
				}
			}
		}
		if black == 0 || white == 0 {
			t.Errorf("%s: %d black and %d white pixels", f, black, white)
		}
		// The quiet zone: the first column is white.
		for y := b.Min.Y; y < b.Max.Y; y++ {
			if r, _, _, _ := img.At(b.Min.X, y).RGBA(); r != 0xffff {
				t.Errorf("%s: no quiet zone on the left", f)
				break
			}
		}
	}
}

// TestPNGScans reads the images back with zbarimg, when it is installed.
func TestPNGScans(t *testing.T) {
	zbar, err := exec.LookPath("zbarimg")
	if err != nil {
		t.Skip("zbarimg is not installed")
	}
	// The symbologies zbar reads, and the names it gives them.
	for f, name := range map[Format]string{Code128: "CODE-128", Code39: "CODE-39", EAN13: "EAN-13", EAN8: "EAN-8", QR: "QR-Code"} {
		data, err := PNG(f, samples[f])
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), string(f)+".png")
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.CommandContext(t.Context(), zbar, "--quiet", file).Output() //nolint:gosec // G204: test
		if want := name + ":" + samples[f]; err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s: zbarimg read %q (%v), want %q", f, out, err, want)
		}
	}
}

func TestCheck(t *testing.T) {
	for f, value := range samples {
		if err := Check(f, value); err != nil {
			t.Errorf("Check(%s, %q) = %v", f, value, err)
		}
	}
	if err := Check(EAN13, "400638133393"); err != nil {
		t.Errorf("EAN-13 without its check digit: %v", err)
	}
	// Linear formats up to MaxLinearLength, the others further.
	if err := Check(Code128, strings.Repeat("A", MaxLinearLength)); err != nil {
		t.Errorf("Code 128 of %d characters: %v", MaxLinearLength, err)
	}
	if err := Check(PDF417, strings.Repeat("A", MaxLinearLength+40)); err != nil {
		t.Errorf("PDF417 of %d characters: %v", MaxLinearLength+40, err)
	}
	for _, c := range []struct {
		f     Format
		value string
	}{
		{Code128, ""},
		{EAN13, "4006381333932"}, // wrong check digit
		{EAN13, "40063813339"},
		{EAN13, "40063813339AB"},
		{EAN8, "963850"},
		{Code128, strings.Repeat("1", 81)},
		{Code128, strings.Repeat("A", MaxLinearLength+1)},
		{Code39, strings.Repeat("A", MaxLinearLength+1)},
		{QR, strings.Repeat("x", MaxValueLength+1)},
		{Code128, "ab\xff\xfe"},
		{None, "123"},
		{"code11", "123"},
	} {
		err := Check(c.f, c.value)
		if !errors.Is(err, ErrValue) {
			t.Errorf("Check(%s, %q) = %v, want ErrValue", c.f, c.value, err)
		}
		if c.value != "" && err != nil && strings.Contains(err.Error(), c.value) {
			t.Errorf("the error repeats the value: %v", err)
		}
	}
}

func TestFormats(t *testing.T) {
	for _, f := range Formats {
		if !f.Valid() {
			t.Errorf("%s is not valid", f)
		}
	}
	if Format("code11").Valid() || !QR.Square() || Code128.Square() {
		t.Error("Valid or Square")
	}
}
