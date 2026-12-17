package logo_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/logo"
)

// A 1x1 opaque WebP.
const webp1x1 = "UklGRiQAAABXRUJQVlA4IBgAAAAwAQCdASoBAAEAAwA0JaQAA3AA/vuUAAA="

var (
	white = color.RGBA{255, 255, 255, 255}
	red   = color.RGBA{200, 20, 20, 255}
)

func fill(w, h int, c color.Color) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(m, m.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return m
}

// mark is a transparent picture with a filled middle.
func mark(c color.Color) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(m, image.Rect(50, 50, 150, 150), image.NewUniform(c), image.Point{}, draw.Src)
	return m
}

func encPNG(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func normalize(t *testing.T, raw []byte) (image.Image, []byte) {
	t.Helper()
	out, err := logo.Normalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	m, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := m.Bounds(); b.Dx() != logo.Side || b.Dy() != logo.Side {
		t.Fatalf("stored logo is %v, want %d square", b, logo.Side)
	}
	if o, ok := m.(interface{ Opaque() bool }); !ok || !o.Opaque() {
		t.Fatal("stored logo is not opaque")
	}
	return m, out
}

func at(m image.Image, x, y int) color.RGBA { return color.RGBAModel.Convert(m.At(x, y)).(color.RGBA) }

func near(a, b color.RGBA) bool {
	d := func(x, y uint8) bool { return max(x, y)-min(x, y) <= 6 }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

func TestNormalizeAcceptsPNGJPEGAndWebP(t *testing.T) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, fill(300, 300, red), nil); err != nil {
		t.Fatal(err)
	}
	webp, err := base64.StdEncoding.DecodeString(webp1x1)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"png": encPNG(t, fill(300, 300, red)), "jpeg": jpg.Bytes()} {
		if m, _ := normalize(t, raw); !near(at(m, 64, 64), red) {
			t.Errorf("%s: middle is %v, want %v", name, at(m, 64, 64), red)
		}
	}
	normalize(t, webp)
}

func TestNormalizeKeepsTheWholePictureOnAPlate(t *testing.T) {
	// A picture with its own background extends it into the square.
	m, _ := normalize(t, encPNG(t, fill(400, 100, red)))
	if !near(at(m, 64, 2), red) {
		t.Errorf("margin of a red banner is %v, want red", at(m, 64, 2))
	}
	// A transparent one sits on a plate its ink can be seen on.
	m, _ = normalize(t, encPNG(t, mark(color.RGBA{20, 20, 30, 255})))
	if at(m, 1, 1) != white {
		t.Errorf("dark ink sits on %v, want white", at(m, 1, 1))
	}
	m, _ = normalize(t, encPNG(t, mark(white)))
	if p := at(m, 1, 1); p.R > 60 || !near(at(m, 64, 64), white) {
		t.Errorf("white ink sits on %v, want near-black", p)
	}
	// Ink that touches the corner is not a background.
	for name, c := range map[string]color.RGBA{"black": {0, 0, 0, 255}, "blue": {20, 40, 160, 255}, "white": white} {
		e := image.NewNRGBA(image.Rect(0, 0, 200, 200))
		for _, bar := range []image.Rectangle{image.Rect(0, 0, 40, 200), image.Rect(0, 0, 200, 40), image.Rect(0, 160, 200, 200)} {
			draw.Draw(e, bar, image.NewUniform(c), image.Point{}, draw.Src)
		}
		m, _ = normalize(t, encPNG(t, e))
		if ink, back := at(m, 5, 5), at(m, 80, 64); !near(ink, c) || (back == white) == (c == white) {
			t.Errorf("a tight %s E has ink %v on %v", name, ink, back)
		}
	}
	// A pale symbol over a smaller black word: white keeps the word readable.
	two := image.NewNRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(two, image.Rect(40, 10, 160, 130), image.NewUniform(color.RGBA{255, 204, 0, 255}), image.Point{}, draw.Src)
	draw.Draw(two, image.Rect(20, 150, 180, 180), image.NewUniform(color.Black), image.Point{}, draw.Src)
	if m, _ = normalize(t, encPNG(t, two)); at(m, 1, 1) != white {
		t.Errorf("a black word sits on %v, want white", at(m, 1, 1))
	}
	// A sliver still has one pixel of height.
	normalize(t, encPNG(t, fill(1000, 1, red)))
}

// chunk appends a PNG chunk before IEND.
func chunk(raw []byte, kind string, data []byte) []byte {
	end := len(raw) - 12
	var c bytes.Buffer
	_ = binary.Write(&c, binary.BigEndian, uint32(len(data)))
	body := append([]byte(kind), data...)
	c.Write(body)
	_ = binary.Write(&c, binary.BigEndian, crc32.ChecksumIEEE(body))
	return append(append(append([]byte{}, raw[:end]...), c.Bytes()...), raw[end:]...)
}

func TestNormalizeDropsMetadataAndTrailingBytes(t *testing.T) {
	const secret = "GPS 33.9 N 117.9 W"
	raw := chunk(encPNG(t, fill(50, 50, red)), "tEXt", []byte("Comment\x00"+secret))
	raw = append(raw, "<script>"+secret+"</script>"...)
	if !bytes.Contains(raw, []byte(secret)) {
		t.Fatal("the fixture carries no metadata")
	}
	_, out := normalize(t, raw)
	if bytes.Contains(out, []byte(secret)) || bytes.Contains(out, []byte("tEXt")) || bytes.Contains(out, []byte("<script>")) {
		t.Fatal("the stored logo kept bytes of the upload")
	}
}

func TestNormalizeRefuses(t *testing.T) {
	var g bytes.Buffer
	if err := gif.Encode(&g, fill(10, 10, red), nil); err != nil {
		t.Fatal(err)
	}
	ok := encPNG(t, fill(10, 10, red))
	wide := append([]byte{}, ok...) // a header that claims far more than it holds
	binary.BigEndian.PutUint32(wide[16:], 60000)
	binary.BigEndian.PutUint32(wide[29:], crc32.ChecksumIEEE(wide[12:29]))
	for name, c := range map[string]struct {
		raw  []byte
		want error
	}{
		"svg":         {[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`), logo.ErrType},
		"svg, xml":    {[]byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`), logo.ErrType},
		"gif":         {g.Bytes(), logo.ErrType},
		"html":        {[]byte("<!doctype html><p>hi"), logo.ErrType},
		"empty":       {nil, logo.ErrType},
		"a url":       {[]byte("https://example.com/logo.png"), logo.ErrType},
		"dimensions":  {wide, logo.ErrDimensions},
		"truncated":   {ok[:len(ok)-30], logo.ErrUnreadable},
		"header only": {ok[:10], logo.ErrUnreadable},
		"webp header": {[]byte("RIFF\x10\x00\x00\x00WEBPVP8 " + strings.Repeat("x", 20)), logo.ErrUnreadable},
		"transparent": {encPNG(t, image.NewNRGBA(image.Rect(0, 0, 20, 20))), logo.ErrBlank},
	} {
		if out, err := logo.Normalize(c.raw); !errors.Is(err, c.want) || out != nil {
			t.Errorf("%s: %d bytes, %v, want %v", name, len(out), err, c.want)
		}
	}
}

// The worst picture to compress still fits the account table's 400 KB item
// with room to spare.
func TestNormalizeBoundsTheStoredSize(t *testing.T) {
	m := image.NewNRGBA(image.Rect(0, 0, logo.Side, logo.Side))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range m.Pix {
		m.Pix[i] = uint8(rng.UintN(256))
		if i%4 == 3 {
			m.Pix[i] = 255
		}
	}
	_, out := normalize(t, encPNG(t, m))
	if len(out) > 52<<10 {
		t.Errorf("noise is stored as %d bytes", len(out))
	}
	t.Logf("worst case: %d bytes", len(out))
}

// exif puts an Orientation tag in front of a JPEG's own segments.
func exif(jpg []byte, order binary.AppendByteOrder, mark string, o uint16) []byte {
	b := []byte("Exif\x00\x00" + mark)
	b = order.AppendUint16(b, 42)
	b = order.AppendUint32(b, 8)      // the directory follows
	b = order.AppendUint16(b, 2)      // two entries
	b = order.AppendUint16(b, 0x010f) // a camera make, to be skipped
	b = append(b, make([]byte, 10)...)
	b = order.AppendUint16(b, 0x0112)
	b = order.AppendUint16(b, 3)
	b = order.AppendUint32(b, 1)
	b = order.AppendUint16(b, o)
	b = order.AppendUint16(b, 0)
	out := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(b)+2))
	return append(append(out, b...), jpg[2:]...)
}

// The stored picture is 200 by 100 with a red block in its top left quarter.
// Each orientation says where that corner belongs when it is seen upright.
func TestNormalizeTurnsAJPEGUpright(t *testing.T) {
	blue := color.RGBA{20, 20, 200, 255}
	m := fill(200, 100, blue)
	draw.Draw(m, image.Rect(0, 0, 100, 50), image.NewUniform(red), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, m, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	jpg := buf.Bytes()
	// Quarter centres of the 128 by 64 picture, centred on the plate, and of
	// the 64 by 128 one when it is turned on its side.
	flat := map[string]image.Point{"top left": {32, 48}, "top right": {96, 48}, "bottom left": {32, 80}, "bottom right": {96, 80}}
	side := map[string]image.Point{"top left": {48, 32}, "top right": {80, 32}, "bottom left": {48, 96}, "bottom right": {80, 96}}
	check := func(name string, raw []byte, spots map[string]image.Point, corner string) {
		t.Helper()
		got, _ := normalize(t, raw)
		for where, p := range spots {
			want := blue
			if where == corner {
				want = red
			}
			if c := at(got, p.X, p.Y); !near(c, want) {
				t.Errorf("%s: %s is %v, want %v", name, where, c, want)
			}
		}
	}
	for i, corner := range []string{"top left", "top right", "bottom right", "bottom left", "top left", "top right", "bottom right", "bottom left"} {
		o, spots := uint16(i+1), flat
		if o >= 5 {
			spots = side
		}
		check(fmt.Sprintf("II %d", o), exif(jpg, binary.LittleEndian, "II", o), spots, corner)
		check(fmt.Sprintf("MM %d", o), exif(jpg, binary.BigEndian, "MM", o), spots, corner)
	}
	// A tag that makes no sense is ignored, and never reads out of bounds.
	check("no tag", jpg, flat, "top left")
	check("orientation 9", exif(jpg, binary.LittleEndian, "II", 9), flat, "top left")
	check("bad byte order", exif(jpg, binary.LittleEndian, "XX", 6), flat, "top left")
	far := exif(jpg, binary.LittleEndian, "II", 6)
	binary.LittleEndian.PutUint32(far[16:], 0xfffffff0) // the directory offset
	check("far directory", far, flat, "top left")
	short := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 12}, "Exif\x00\x00II*\x00"...)
	check("short block", append(short, jpg[2:]...), flat, "top left")
}
