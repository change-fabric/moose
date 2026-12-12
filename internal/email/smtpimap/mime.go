package smtpimap

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strconv"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"

	"github.com/change-fabric/moose/internal/email/provider"
)

// wordDecoder decodes RFC 2047 words in any charset go-message knows.
var wordDecoder = &mime.WordDecoder{CharsetReader: charset.Reader}

func decodeHeader(s string) string {
	d, err := wordDecoder.DecodeHeader(s)
	if err != nil {
		return s
	}
	return d
}

func parseAddresses(h mail.Header, key string) []provider.Address {
	v := h.Get(key)
	if v == "" {
		return nil
	}
	p := mail.AddressParser{WordDecoder: wordDecoder}
	list, err := p.ParseList(v)
	if err != nil {
		return nil
	}
	out := make([]provider.Address, len(list))
	for i, a := range list {
		out[i] = provider.Address{Name: a.Name, Email: a.Address}
	}
	return out
}

// bodies returns the first text/plain and text/html parts of raw that are not
// attachments, decoded to UTF-8. raw may be a truncated prefix of a message.
func bodies(raw []byte) (text, html string) {
	e, err := message.Read(bytes.NewReader(raw))
	if e == nil || (err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err)) {
		return "", ""
	}
	var walk func(e *message.Entity)
	walk = func(e *message.Entity) {
		if mr := e.MultipartReader(); mr != nil {
			for {
				part, err := mr.NextPart()
				if part == nil || errors.Is(err, io.EOF) {
					return
				}
				if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
					return
				}
				walk(part)
			}
		}
		mt, _, _ := e.Header.ContentType()
		if disp, _, _ := e.Header.ContentDisposition(); disp == "attachment" {
			return
		}
		switch mt {
		case "text/plain":
			if text == "" {
				b, _ := io.ReadAll(io.LimitReader(e.Body, provider.MaxDraftRaw*4))
				text = string(b)
			}
		case "text/html":
			if html == "" {
				b, _ := io.ReadAll(io.LimitReader(e.Body, provider.MaxDraftRaw*4))
				html = string(b)
			}
		}
	}
	walk(e)
	return text, html
}

// attachments lists the attachment parts of a body structure. The id is the
// IMAP part path ("2", "1.3"), the same numbering BODY[<part>] uses.
func attachments(bs imap.BodyStructure) []provider.AttachmentMeta {
	var out []provider.AttachmentMeta
	if bs == nil {
		return nil
	}
	bs.Walk(func(path []int, part imap.BodyStructure) bool {
		sp, ok := part.(*imap.BodyStructureSinglePart)
		if !ok || len(path) == 0 || !isAttachment(sp) {
			return true
		}
		out = append(out, provider.AttachmentMeta{
			ID: partPath(path), Filename: sp.Filename(), MIMEType: sp.MediaType(), Size: decodedSize(sp),
		})
		return true
	})
	return out
}

func isAttachment(sp *imap.BodyStructureSinglePart) bool {
	if d := sp.Disposition(); d != nil && strings.EqualFold(d.Value, "attachment") {
		return true
	}
	if sp.Filename() != "" {
		return true
	}
	mt := sp.MediaType()
	return mt != "text/plain" && mt != "text/html"
}

func decodedSize(sp *imap.BodyStructureSinglePart) int64 {
	if strings.EqualFold(sp.Encoding, "base64") {
		return int64(sp.Size) / 4 * 3
	}
	return int64(sp.Size)
}

func partPath(path []int) string {
	var sb strings.Builder
	for i, n := range path {
		if i > 0 {
			sb.WriteByte('.')
		}
		sb.WriteString(strconv.Itoa(n))
	}
	return sb.String()
}

func parsePartPath(s string) ([]int, bool) {
	if s == "" {
		return nil, false
	}
	var out []int
	for _, p := range strings.Split(s, ".") {
		n := 0
		if p == "" || len(p) > 6 {
			return nil, false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return nil, false
			}
			n = n*10 + int(c-'0')
		}
		if n == 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// findPart returns the single part at path in bs.
func findPart(bs imap.BodyStructure, path []int) *imap.BodyStructureSinglePart {
	var found *imap.BodyStructureSinglePart
	if bs == nil {
		return nil
	}
	bs.Walk(func(p []int, part imap.BodyStructure) bool {
		if sp, ok := part.(*imap.BodyStructureSinglePart); ok && samePath(p, path) {
			found = sp
		}
		return true
	})
	return found
}

func samePath(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// decodePart undoes a part's Content-Transfer-Encoding.
func decodePart(enc string, data []byte) io.Reader {
	switch strings.ToLower(enc) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &skipLineBreaks{bytes.NewReader(data)})
	case "quoted-printable":
		return quotedprintable.NewReader(bytes.NewReader(data))
	}
	return bytes.NewReader(data)
}

// skipLineBreaks drops CR, LF and spaces from a base64 stream.
type skipLineBreaks struct{ r io.Reader }

func (s *skipLineBreaks) Read(p []byte) (int, error) {
	for {
		n, err := s.r.Read(p)
		out := p[:0]
		for _, c := range p[:n] {
			if c != '\r' && c != '\n' && c != ' ' && c != '\t' {
				out = append(out, c)
			}
		}
		if len(out) > 0 || err != nil {
			return len(out), err
		}
	}
}
