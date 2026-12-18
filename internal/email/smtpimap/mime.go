package smtpimap

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"

	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/htmltext"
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
// A message with HTML and no text/plain part, or a blank one, gets its text
// from the HTML.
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
	if strings.TrimSpace(text) == "" && html != "" {
		text = htmlToText(html)
	}
	return text, html
}

// htmlToText is the text of an HTML body, by the same converter the mail
// tools use: scripts, styles and hidden elements are dropped, block elements
// and <br> end lines, entities are decoded and whitespace collapses.
func htmlToText(s string) string { return htmltext.Convert(s) }

// snippetLen is how many runes of the body text a snippet keeps.
const snippetLen = 200

// snippet is the start of text on one line.
func snippet(text string) string {
	s := strings.Join(strings.Fields(text), " ")
	if r := []rune(s); len(r) > snippetLen {
		s = string(r[:snippetLen])
	}
	return s
}

// mimePart is one leaf MIME part, read from a BODY structure or from the raw
// message. path is the IMAP part path BODY[<part>] uses: a single-part message
// is [1], the children of a multipart are [1], [2], ..., and a nested
// multipart numbers its children [n,1], [n,2], .... size is the decoded size
// (an estimate for a base64 part read from a body structure). body is the
// encoded part body, set only for a part read from the raw message.
type mimePart struct {
	path        []int
	mediaType   string
	filename    string
	disposition string
	encoding    string
	size        int64
	body        []byte
	// known is set once the part's MIME header (its disposition) was read:
	// from an extended structure, the raw message or a .MIME fetch.
	known bool
}

// structureParts lists the leaf parts of a body structure, basic or extended.
func structureParts(bs imap.BodyStructure) []mimePart {
	if bs == nil {
		return nil
	}
	var out []mimePart
	bs.Walk(func(path []int, part imap.BodyStructure) bool {
		sp, ok := part.(*imap.BodyStructureSinglePart)
		if !ok || len(path) == 0 {
			return true
		}
		mp := mimePart{
			path: append([]int(nil), path...), mediaType: sp.MediaType(), filename: sp.Filename(),
			encoding: strings.ToLower(sp.Encoding), size: decodedSize(sp), known: sp.Extended != nil,
		}
		if d := sp.Disposition(); d != nil {
			mp.disposition = strings.ToLower(d.Value)
		}
		out = append(out, mp)
		return true
	})
	return out
}

// maxMIMEDepth bounds how deep rawParts follows nested multiparts.
const maxMIMEDepth = 32

// rawParts parses a raw message with net/mail and mime/multipart and lists its
// leaf parts with the path numbering structureParts gives. raw may be a
// truncated prefix: the parts read before the cut come back with the error.
func rawParts(raw []byte) ([]mimePart, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(msg.Body)
	if err != nil {
		return nil, err
	}
	var out []mimePart
	var walk func(h textproto.MIMEHeader, body []byte, path []int) error
	walk = func(h textproto.MIMEHeader, body []byte, path []int) error {
		mt, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
		if strings.HasPrefix(mt, "multipart/") && params["boundary"] != "" {
			if len(path) >= maxMIMEDepth {
				return errors.New("smtpimap: mime nesting too deep")
			}
			mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
			for i := 1; ; i++ {
				p, err := mr.NextRawPart()
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return err
				}
				// A read cut short inside this part still keeps its
				// header and what came of its body, then stops.
				b, readErr := io.ReadAll(p)
				if err := walk(p.Header, b, append(append([]int(nil), path...), i)); err != nil {
					return err
				}
				if readErr != nil {
					return readErr
				}
			}
		}
		if len(path) == 0 {
			path = []int{1}
		}
		out = append(out, partFromHeader(h, path, body))
		return nil
	}
	err = walk(textproto.MIMEHeader(msg.Header), body, nil)
	return out, err
}

// partFromHeader reads a part's metadata from its MIME header.
func partFromHeader(h textproto.MIMEHeader, path []int, body []byte) mimePart {
	mt, ctParams, _ := mime.ParseMediaType(h.Get("Content-Type"))
	if mt == "" {
		mt = "text/plain"
	}
	disp, dParams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	name := dParams["filename"]
	if name == "" {
		name = ctParams["name"]
	}
	enc := strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding")))
	if enc == "" {
		enc = "7bit"
	}
	mp := mimePart{path: path, mediaType: mt, filename: decodeHeader(name), disposition: strings.ToLower(disp), encoding: enc, body: body, known: true}
	if body != nil {
		n, _ := io.Copy(io.Discard, decodePart(enc, body))
		mp.size = n
	}
	return mp
}

// withHeaders fills in the disposition and filename a basic BODY structure
// does not carry, from the same parts read out of the raw message.
func withHeaders(parts, fromRaw []mimePart) []mimePart {
	for i := range parts {
		if r := findPart(fromRaw, parts[i].path); r != nil {
			parts[i].disposition, parts[i].known = r.disposition, true
			if r.filename != "" {
				parts[i].filename = r.filename
			}
		}
	}
	return parts
}

// attachments lists the attachment parts. The id is the IMAP part path
// ("2", "1.3"), the same numbering BODY[<part>] uses.
func attachments(parts []mimePart) []provider.AttachmentMeta {
	var out []provider.AttachmentMeta
	for _, p := range parts {
		if isAttachment(p) {
			out = append(out, provider.AttachmentMeta{ID: partPath(p.path), Filename: p.filename, MIMEType: p.mediaType, Size: p.size})
		}
	}
	return out
}

func isAttachment(p mimePart) bool {
	if p.disposition == "attachment" || p.filename != "" {
		return true
	}
	return p.mediaType != "text/plain" && p.mediaType != "text/html"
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

// findPart returns the part at path, or nil.
func findPart(parts []mimePart, path []int) *mimePart {
	for i := range parts {
		if samePath(parts[i].path, path) {
			return &parts[i]
		}
	}
	return nil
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
