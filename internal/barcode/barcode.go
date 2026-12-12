// Package barcode checks the values of the barcode formats that Kartenn
// draws, and renders them as PNG images, always black on white, whatever
// the theme: checkout scanners read dark bars on a light background.
package barcode

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strings"
	"unicode/utf8"

	bc "github.com/boombuler/barcode"
	"github.com/boombuler/barcode/aztec"
	"github.com/boombuler/barcode/code128"
	"github.com/boombuler/barcode/code39"
	"github.com/boombuler/barcode/datamatrix"
	"github.com/boombuler/barcode/ean"
	"github.com/boombuler/barcode/pdf417"
	"github.com/boombuler/barcode/qr"
)

// Format is a barcode symbology, or None for a card shown as its number.
type Format string

// The formats Kartenn draws. Code 128 is the default: most gift cards use it.
const (
	None       Format = "none"
	Code128    Format = "code128"
	Code39     Format = "code39"
	EAN13      Format = "ean13"
	EAN8       Format = "ean8"
	QR         Format = "qr"
	DataMatrix Format = "datamatrix"
	PDF417     Format = "pdf417"
	Aztec      Format = "aztec"
)

// Formats lists the formats in the order of the card form.
var Formats = []Format{Code128, QR, EAN13, EAN8, Code39, DataMatrix, PDF417, Aztec, None}

// MaxValueLength bounds a barcode value, in bytes; MaxLinearLength that
// of a linear format, which a phone screen cannot draw much longer.
const (
	MaxValueLength  = 512
	MaxLinearLength = 80
)

// ErrValue means that the value cannot be drawn in the format. It never
// holds the value, a card code.
var ErrValue = errors.New("the value cannot be drawn in this barcode format")

// Valid tells whether f is a known format.
func (f Format) Valid() bool { return slices.Contains(Formats, f) }

// Linear tells whether the format is a row of bars.
func (f Format) Linear() bool { return f == Code128 || f == Code39 || f == EAN13 || f == EAN8 }

// Square tells whether the format is a square matrix, shown smaller than
// the linear ones.
func (f Format) Square() bool { return f == QR || f == DataMatrix || f == Aztec }

// Check tells whether value can be drawn in format f.
func Check(f Format, value string) error {
	_, err := encode(f, value)
	return err
}

func encode(f Format, value string) (bc.Barcode, error) {
	if value == "" || len(value) > MaxValueLength || f.Linear() && len(value) > MaxLinearLength || !utf8.ValidString(value) {
		return nil, ErrValue
	}
	var (
		code bc.Barcode
		err  error
	)
	switch f {
	case Code128:
		code, err = code128.Encode(value)
	case Code39:
		code, err = code39.Encode(strings.ToUpper(value), false, false)
	case EAN13:
		if !digits(value, 12, 13) {
			return nil, ErrValue
		}
		code, err = ean.Encode(value)
	case EAN8:
		if !digits(value, 7, 8) {
			return nil, ErrValue
		}
		code, err = ean.Encode(value)
	case QR:
		code, err = qr.Encode(value, qr.M, qr.Auto)
	case DataMatrix:
		code, err = datamatrix.Encode(value)
	case PDF417:
		code, err = pdf417.Encode(value, 2)
	case Aztec:
		code, err = aztec.Encode([]byte(value), aztec.DEFAULT_EC_PERCENT, aztec.DEFAULT_LAYERS)
	default:
		return nil, ErrValue
	}
	// The library's errors may repeat the value.
	if err != nil {
		return nil, ErrValue
	}
	return code, nil
}

// digits tells whether s has only digits, and one of the lengths.
func digits(s string, lengths ...int) bool {
	if !slices.Contains(lengths, len(s)) {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Sizes of the rendered images, in pixels.
const (
	linearModule = 3   // width of the narrowest bar
	linearHeight = 160 // height of the bars
	linearQuiet  = 10  // modules of white on each side
	matrixQuiet  = 4   // modules of white around a matrix
	targetWidth  = 640 // width a matrix code tends to
)

// PNG draws the value in format f, black on white with a quiet zone.
func PNG(f Format, value string) ([]byte, error) {
	code, err := encode(f, value)
	if err != nil {
		return nil, err
	}
	b := code.Bounds()
	w, h := b.Dx(), b.Dy()
	// sx, sy: pixels of a module; qx: modules of quiet zone on each side;
	// qy: pixels of quiet zone above and below.
	sx, sy, qx, qy := linearModule, linearHeight, linearQuiet, 0
	if h > 1 { // a matrix, or the stacked rows of PDF417
		sx = max(2, min(10, targetWidth/(w+2*matrixQuiet)))
		sy, qx, qy = sx, matrixQuiet, matrixQuiet*sx
	}
	img := image.NewGray(image.Rect(0, 0, (w+2*qx)*sx, h*sy+2*qy))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	for y := range h {
		for x := range w {
			if !dark(code.At(b.Min.X+x, b.Min.Y+y)) {
				continue
			}
			for py := range sy {
				row := (qy+y*sy+py)*img.Stride + (qx+x)*sx
				for px := range sx {
					img.Pix[row+px] = 0
				}
			}
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func dark(c color.Color) bool {
	return color.GrayModel.Convert(c).(color.Gray).Y < 0x80
}
