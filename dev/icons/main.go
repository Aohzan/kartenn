// Command icons draws the PNG icons of the web app manifest with the mark
// of static/icons/favicon.svg: an ink card with a lime strip. The PNG files
// are committed; run `mise run icons` after a change of the mark.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"os"
	"path/filepath"
)

var (
	paper = color.RGBA{0xf3, 0xef, 0xe8, 0xff}
	ink   = color.RGBA{0x15, 0x15, 0x15, 0xff}
	lime  = color.RGBA{0xd4, 0xff, 0x3a, 0xff}
)

// rect is a rounded rectangle in the 32 units of favicon.svg.
type rect struct{ x, y, w, h, r float64 }

var (
	cardShape  = rect{1, 5, 30, 22, 7}
	stripShape = rect{6, 12, 20, 3.5, 1.75}
)

// icon is one PNG file: the mark takes scale of its side, on background
// (transparent when nil).
type icon struct {
	name       string
	size       int
	background *color.RGBA
	scale      float64
}

var icons = []icon{
	{"icon-192.png", 192, nil, 1},
	{"icon-512.png", 512, nil, 1},
	// Maskable: launchers crop to a circle of 80 % of the side at most,
	// which the corners of the card must stay inside.
	{"icon-maskable-512.png", 512, &paper, 0.64},
	// iOS rounds the corners itself and wants no transparency.
	{"apple-touch-icon.png", 180, &paper, 0.78},
}

func main() {
	out := flag.String("out", "internal/web/static/icons", "directory of the PNG files")
	flag.Parse()
	for _, ic := range icons {
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, draw(ic)); err != nil {
			log.Fatal(err)
		}
		name := filepath.Join(*out, ic.name)
		if err := os.WriteFile(name, buf.Bytes(), 0o644); err != nil { //nolint:gosec // G306: a public image
			log.Fatal(err)
		}
		fmt.Println(name)
	}
}

// samples is the number of samples per pixel side, for antialiasing.
const samples = 4

// draw renders an icon: each pixel averages samples² points, each the
// color of the topmost shape that contains it.
func draw(ic icon) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, ic.size, ic.size))
	unit := float64(ic.size) * ic.scale / 32
	offset := float64(ic.size) * (1 - ic.scale) / 2
	for py := range ic.size {
		for px := range ic.size {
			var r, g, b, a int
			for sy := range samples {
				for sx := range samples {
					x := (float64(px) + (float64(sx)+0.5)/samples - offset) / unit
					y := (float64(py) + (float64(sy)+0.5)/samples - offset) / unit
					c := color.RGBA{}
					switch {
					case stripShape.contains(x, y):
						c = lime
					case cardShape.contains(x, y):
						c = ink
					case ic.background != nil:
						c = *ic.background
					}
					r, g, b, a = r+int(c.R), g+int(c.G), b+int(c.B), a+int(c.A)
				}
			}
			n := samples * samples
			// Premultiplied: transparent samples add nothing to the color.
			img.SetRGBA(px, py, color.RGBA{uint8(r / n), uint8(g / n), uint8(b / n), uint8(a / n)}) //nolint:gosec // G115: averages of bytes
		}
	}
	return img
}

// contains tells whether the point is inside the rounded rectangle.
func (s rect) contains(x, y float64) bool {
	if x < s.x || x > s.x+s.w || y < s.y || y > s.y+s.h {
		return false
	}
	dx := max(s.x+s.r-x, x-(s.x+s.w-s.r), 0)
	dy := max(s.y+s.r-y, y-(s.y+s.h-s.r), 0)
	return dx*dx+dy*dy <= s.r*s.r
}
