// Package logo turns a picture an owner uploads for an account into the one
// form moose keeps: a small opaque square PNG. The upload is decoded and drawn
// again, so nothing of the original file survives (no metadata, no trailing
// bytes), and it is never fetched from anywhere.
package logo

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"
	"slices"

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
	if kind == "image/jpeg" { // browsers disagree on turning a WebP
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

// plates are what a transparent picture can sit on, in order of preference.
// The grey is for ink that is part white and part black.
var plates = []color.RGBA{
	{R: 0xff, G: 0xff, B: 0xff, A: 0xff},
	{R: 0x18, G: 0x19, B: 0x1d, A: 0xff},
	{R: 0x75, G: 0x75, B: 0x75, A: 0xff},
}

// plate picks what goes behind the picture. A stored logo is opaque so it looks
// the same in light and dark mode. A picture with its own background extends
// it. A transparent one gets the first plate its ink can be seen on, or failing
// that the one that shows it best. ok is false when there is nothing to see.
func plate(m *image.RGBA) (back color.RGBA, ok bool) {
	// Only ink beside something clearer touches the plate: white lettering
	// inside a dark badge does not need a dark plate. So each pixel counts for
	// as much as the alpha falls towards its neighbours, by luminance.
	var edge [256]int
	cover, total := 0, 0
	hole := false
	b := m.Bounds()
	for y := range b.Dy() {
		for x := range b.Dx() {
			c := m.RGBAAt(x, y)
			a := int(c.A)
			if a < 128 && x > 0 && y > 0 && x < b.Dx()-1 && y < b.Dy()-1 {
				hole = true
			}
			if a == 0 {
				continue
			}
			cover += a
			fall := 0
			for _, n := range []color.RGBA{m.RGBAAt(x-1, y), m.RGBAAt(x+1, y), m.RGBAAt(x, y-1), m.RGBAAt(x, y+1)} {
				fall += max(0, a-int(n.A))
			}
			straight := func(v uint8) uint8 { return uint8(min(255, int(v)*255/a)) }
			edge[int(luminance(straight(c.R), straight(c.G), straight(c.B))*255+0.5)] += fall
			total += fall
		}
	}
	if cover == 0 {
		return color.RGBA{}, false
	}
	// A stray soft pixel on the edge does not make a picture transparent. A
	// see-through pixel inside it does: it may be a letter cut out of a tile,
	// which a plate of the tile's own colour would fill in.
	if c := m.RGBAAt(0, 0); c.A >= 250 && !hole && cover*100 >= 95*255*b.Dx()*b.Dy() {
		c.A = 255
		return c, true
	}
	best := 0.0
	for _, p := range plates {
		on := luminance(p.R, p.G, p.B)
		byContrast := make([]int, len(edge))
		for l := range byContrast {
			byContrast[l] = l
		}
		against := func(l int) float64 { return contrast(float64(l)/255, on) }
		slices.SortFunc(byContrast, func(a, b int) int { return cmp.Compare(against(a), against(b)) })
		// What all but the worst tenth of the ink reaches, so that smoothed
		// edges do not decide.
		worst, seen := 0.0, 0
		for _, l := range byContrast {
			if seen += edge[l]; seen*10 > total {
				worst = against(l)
				break
			}
		}
		if worst >= minContrast {
			return p, true
		}
		if worst > best {
			back, best = p, worst
		}
	}
	return back, true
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
