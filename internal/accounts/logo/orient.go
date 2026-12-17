package logo

import (
	"encoding/binary"
	"image"
)

// orientation reads the EXIF Orientation of a JPEG, 1 to 8. A camera stores a
// portrait photo sideways and says so here; the tag is dropped with the rest of
// the metadata, so it has to be acted on first. Anything missing or malformed
// is 1, upright.
func orientation(jpg []byte) int {
	// Segments are FF, a marker, and a big-endian length that counts itself.
	for p := 2; p+4 <= len(jpg) && jpg[p] == 0xff; {
		if jpg[p+1] == 0xff {
			p++ // a fill byte: any number of FF may come before a marker
			continue
		}
		marker, size := jpg[p+1], int(binary.BigEndian.Uint16(jpg[p+2:]))
		if marker == 0xda || size < 2 || p+2+size > len(jpg) {
			return 1 // pixels start here, or the file lies about its length
		}
		seg := jpg[p+4 : p+2+size]
		if marker == 0xe1 && len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
			return tiffOrientation(seg[6:])
		}
		p += 2 + size
	}
	return 1
}

// tiffOrientation finds tag 0x0112 in the first directory of an EXIF block.
func tiffOrientation(b []byte) int {
	if len(b) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(b[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	dir := uint64(order.Uint32(b[4:]))
	if dir+2 > uint64(len(b)) {
		return 1
	}
	b = b[dir:]
	n := int(order.Uint16(b))
	for b = b[2:]; n > 0 && len(b) >= 12; n, b = n-1, b[12:] {
		if order.Uint16(b) == 0x0112 {
			if v := int(order.Uint16(b[8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// upright redraws m the way its EXIF orientation says it is meant to be seen.
func upright(m *image.RGBA, o int) *image.RGBA {
	w, h := m.Bounds().Dx(), m.Bounds().Dy()
	// from maps a pixel of the upright picture to the stored one.
	var from func(x, y int) (int, int)
	switch o {
	case 2:
		from = func(x, y int) (int, int) { return w - 1 - x, y }
	case 3:
		from = func(x, y int) (int, int) { return w - 1 - x, h - 1 - y }
	case 4:
		from = func(x, y int) (int, int) { return x, h - 1 - y }
	case 5:
		from = func(x, y int) (int, int) { return y, x }
	case 6:
		from = func(x, y int) (int, int) { return y, h - 1 - x }
	case 7:
		from = func(x, y int) (int, int) { return w - 1 - y, h - 1 - x }
	case 8:
		from = func(x, y int) (int, int) { return w - 1 - y, x }
	default:
		return m
	}
	size := image.Rect(0, 0, w, h)
	if o >= 5 {
		size = image.Rect(0, 0, h, w)
	}
	out := image.NewRGBA(size)
	for y := range size.Dy() {
		for x := range size.Dx() {
			sx, sy := from(x, y)
			out.SetRGBA(x, y, m.RGBAAt(sx, sy))
		}
	}
	return out
}
