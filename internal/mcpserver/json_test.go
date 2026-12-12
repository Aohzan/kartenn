package mcpserver

import (
	"testing"

	"github.com/Aohzan/kartenn/internal/card"
)

func TestRedact(t *testing.T) {
	secrets := card.Secrets{Number: "6035 1234 5678 9012 345", PIN: "a1b2", BarcodeValue: "BAR-77-XYZ-0042"}
	for text, want := range map[string]string{
		"":                                  "",
		"Valid in stores only":              "Valid in stores only",
		"PIN a1b2, thanks":                  "PIN [code hidden], thanks",
		"pin A1B2":                          "pin [code hidden]",
		"pin A1-B2":                         "pin [code hidden]",
		"number 6035123456789012345":        "number [code hidden]",
		"number 6035-1234-5678-9012-345.":   "number [code hidden].",
		"number 6035 1234 5678 9012 345":    "number [code hidden]",
		"starts with 6035 1234, then":       "starts with [code hidden], then",
		"middle 34567890 here":              "middle [code hidden] here",
		"ends 9012345":                      "ends 9012345", // 7 characters: the last 4 are shown anyway
		"barcode bar.77.xyz.0042 (scanned)": "barcode [code hidden] (scanned)",
		"two: 60351234 and a1b2":            "two: [code hidden] and [code hidden]",
		"amount 2345 euros":                 "amount 2345 euros",
		"date 2027/03/31":                   "date 2027/03/31",
		"émile 6035 1299":                   "émile 6035 1299",
		"émile 6035 12345":                  "émile [code hidden]",
		"x60351234y":                        "x[code hidden]y",
	} {
		if got := redact(text, secrets); got != want {
			t.Errorf("redact(%q) = %q, want %q", text, got, want)
		}
	}
	// A short PIN is not hidden: every number of 3 digits would be.
	if got := redact("PIN 123, 123 euros", card.Secrets{PIN: "123"}); got != "PIN 123, 123 euros" {
		t.Errorf("short PIN: %q", got)
	}
	// A short number is hidden whole.
	if got := redact("card 12a45, 12 A 45, 12345", card.Secrets{Number: "12A45"}); got != "card [code hidden], [code hidden], 12345" {
		t.Errorf("short number: %q", got)
	}
}
