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
	"net/http"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"

	"github.com/change-fabric/moose/internal/accounts/palette"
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
	d, ok := decoders[http.DetectContentType(raw)]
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
	src, err := d.decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}

	longest := max(cfg.Width, cfg.Height)
	w, h := max(1, cfg.Width*Side/longest), max(1, cfg.Height*Side/longest)
	fit := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(fit, fit.Bounds(), src, src.Bounds(), draw.Src, nil)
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

// plate picks what goes behind the picture. A stored logo is opaque so it looks
// the same in light and dark mode. A picture with its own background extends it;
// a transparent one gets white, or near-black when its ink is too pale for
// white. ok is false when there is nothing to see.
func plate(m *image.RGBA) (back color.RGBA, ok bool) {
	if c := m.RGBAAt(0, 0); c.A >= 250 {
		c.A = 255
		return c, true
	}
	// RGBA is premultiplied, so these sums are already weighted by alpha.
	var r, g, b, a uint64
	for i := 0; i < len(m.Pix); i += 4 {
		r, g, b, a = r+uint64(m.Pix[i]), g+uint64(m.Pix[i+1]), b+uint64(m.Pix[i+2]), a+uint64(m.Pix[i+3])
	}
	if a == 0 {
		return color.RGBA{}, false
	}
	ink := fmt.Sprintf("#%02x%02x%02x", r*255/a, g*255/a, b*255/a)
	if palette.Contrast(ink, "#ffffff") < minContrast {
		return color.RGBA{R: 0x18, G: 0x19, B: 0x1d, A: 255}, true
	}
	return color.RGBA{R: 255, G: 255, B: 255, A: 255}, true
}
