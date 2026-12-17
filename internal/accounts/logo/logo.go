// Package logo turns a picture an owner uploads for an account into the one
// form moose keeps: a small opaque square PNG. The upload is decoded and drawn
// again, so nothing of the original file survives (no metadata, no trailing
// bytes), and it is never fetched from anywhere.
package logo

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	// Side is the width and height of a stored logo: 32 CSS pixels at 4x.
	Side = 128
	// MaxUpload is the largest file accepted, in bytes.
	MaxUpload = 2 << 20
	// MaxSide is the largest width or height accepted, in pixels. It is checked
	// from the header, before the pixels are decoded, so a small file cannot
	// expand into more memory than the function has.
	MaxSide = 3000
)

// Reasons an upload is refused.
var (
	ErrType       = errors.New("logo: not a PNG, JPEG or WebP image")
	ErrDimensions = errors.New("logo: image is too large")
	ErrUnreadable = errors.New("logo: image could not be decoded")
	ErrBlank      = errors.New("logo: image is fully transparent")
)

// decoder reads one accepted format. The format comes from the file's own
// bytes, never from a name or a Content-Type header, and only these three are
// reachable whatever else the binary registers with package image.
type decoder struct {
	config func(*bytes.Reader) (image.Config, error)
	decode func(*bytes.Reader) (image.Image, error)
}

var decoders = map[string]decoder{
	"image/png": {
		func(r *bytes.Reader) (image.Config, error) { return png.DecodeConfig(r) },
		func(r *bytes.Reader) (image.Image, error) { return png.Decode(r) },
	},
	"image/jpeg": {
		func(r *bytes.Reader) (image.Config, error) { return jpeg.DecodeConfig(r) },
		func(r *bytes.Reader) (image.Image, error) { return jpeg.Decode(r) },
	},
	"image/webp": {
		func(r *bytes.Reader) (image.Config, error) { return webp.DecodeConfig(r) },
		func(r *bytes.Reader) (image.Image, error) { return webp.Decode(r) },
	},
}

// Normalize decodes raw and returns it as a Side by Side opaque PNG. The whole
// picture is kept: one that is not square is centred on a plate.
func Normalize(raw []byte) ([]byte, error) {
	kind := http.DetectContentType(raw)
	d, ok := decoders[kind]
	if !ok {
		return nil, ErrType
	}
	cfg, err := d.config(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if cfg.Width > MaxSide || cfg.Height > MaxSide {
		return nil, ErrDimensions
	}
	if cfg.Width < 1 || cfg.Height < 1 {
		return nil, ErrUnreadable
	}
	turn := 1
	if kind == "image/jpeg" {
		turn = orientation(raw)
	}
	src, err := d.decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}

	longest := max(cfg.Width, cfg.Height)
	w, h := max(1, cfg.Width*Side/longest), max(1, cfg.Height*Side/longest)
	fit := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(fit, fit.Bounds(), src, src.Bounds(), draw.Src, nil)
	fit = upright(fit, turn)
	w, h = fit.Bounds().Dx(), fit.Bounds().Dy()
	back, ok := plate(fit)
	if !ok {
		return nil, ErrBlank
	}
	out := image.NewRGBA(image.Rect(0, 0, Side, Side))
	stddraw.Draw(out, out.Bounds(), image.NewUniform(back), image.Point{}, stddraw.Src)
	at := image.Pt((Side-w)/2, (Side-h)/2)
	stddraw.Draw(out, fit.Bounds().Add(at), fit, image.Point{}, stddraw.Over)

	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// minContrast is WCAG's floor for a graphic against what it sits on.
const minContrast = 3

var (
	white = color.RGBA{R: 255, G: 255, B: 255, A: 255}
	dark  = color.RGBA{R: 0x18, G: 0x19, B: 0x1d, A: 255}
)

// plate picks what goes behind the picture. A stored logo is opaque so it looks
// the same in light and dark mode. An opaque picture extends its own background.
// A transparent one gets white unless its palest ink would be lost there and
// near-black shows its darkest ink better. ok is false when there is nothing to
// see.
func plate(m *image.RGBA) (back color.RGBA, ok bool) {
	// How much ink (alpha) there is at each luminance, in 256 steps.
	var ink [256]int
	total, opaque := 0, true
	for i := 0; i < len(m.Pix); i += 4 {
		a := int(m.Pix[i+3])
		if a < 250 { // scaling can round an opaque pixel down a step
			opaque = false
		}
		if a == 0 {
			continue
		}
		straight := func(v uint8) uint8 { return uint8(min(255, int(v)*255/a)) }
		l := luminance(straight(m.Pix[i]), straight(m.Pix[i+1]), straight(m.Pix[i+2]))
		ink[int(l*255+0.5)] += a
		total += a
	}
	switch {
	case total == 0:
		return color.RGBA{}, false
	case opaque:
		c := m.RGBAAt(0, 0)
		c.A = 255
		return c, true
	}
	// The darkest and the palest ink, each past a tenth of the whole so that
	// smoothed edges do not decide.
	at := func(share int) float64 {
		sum := 0
		for l, n := range ink {
			if sum += n; sum*10 >= total*share {
				return float64(l) / 255
			}
		}
		return 1
	}
	onWhite := contrast(at(9), 1)
	if onWhite >= minContrast || onWhite >= contrast(at(1), luminance(dark.R, dark.G, dark.B)) {
		return white, true
	}
	return dark, true
}

// luminance is WCAG relative luminance.
func luminance(r, g, b uint8) float64 {
	lin := func(v uint8) float64 {
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
}

func contrast(a, b float64) float64 { return (max(a, b) + 0.05) / (min(a, b) + 0.05) }
