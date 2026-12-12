// Package naming holds what makes two spellings of a catalog name the same
// name, the default color of a name, and the hash that names a brand's
// logo in its URL. A leaf package: internal/db uses it in the migrations,
// internal/catalog everywhere else.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"hash/fnv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Key is the identity of a name: NFC, lower case (Unicode), inner spaces
// collapsed to one, trimmed. "Leroy  MERLIN" and "leroy merlin" share it.
// The unique indexes of the brand and provider names are on it, and
// js/offers.js computes the same.
func Key(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFC.String(name))), " ")
}

// Palette is the colors given in turn to the brands created without one:
// the colors of the cards before brands existed.
var Palette = [...]string{"#3643ba", "#f5b400", "#0058a3", "#e6007e", "#004e9f", "#1f6f4a", "#c8102e", "#6b3fa0"}

// DefaultColor picks a color of the palette from a name, as the cards had
// it before brands existed.
func DefaultColor(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(name))))
	return Palette[h.Sum32()%uint32(len(Palette))]
}

// LogoHash names the content of a logo in its URL, kept a year in the
// browsers' caches: 16 hexadecimal digits of its SHA-256. Neither the
// brand's id, which SQLite gives again after a deletion, nor its version,
// which starts again at 1, would tell two logos apart.
func LogoHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}
