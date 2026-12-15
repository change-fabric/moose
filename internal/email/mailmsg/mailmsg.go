// Package mailmsg builds and reads the RFC822 messages moose sends.
//
// Outbound mail is deliberately narrow: Build emits text/plain, text plus an
// HTML alternative, or either with attachments, and only the headers listed in
// allowedHeaders. Parse still accepts plain text only; ParseMultipart reads the
// richer shapes and no tool uses it yet. Parse is the single
// reader every send step shares, so the preview the approver shows, the
// recipients the policy checks and the bytes that go out are all derived from
// the same parse of the same bytes.
package mailmsg

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/change-fabric/moose/internal/email/provider"
)

// MaxRaw is the largest message, as raw bytes, moose builds, reads or sends.
const MaxRaw = provider.MaxDraftRaw

// MaxRecipients bounds To, Cc and Bcc together.
const MaxRecipients = 100

// Problem is a draft that cannot be sent. Its text is written for the person
// or agent who has to fix the draft, and is safe to show them.
type Problem struct{ Msg string }

func (p *Problem) Error() string { return p.Msg }

func problemf(format string, a ...any) error { return &Problem{Msg: fmt.Sprintf(format, a...)} }

// IsProblem reports whether err is a Problem.
func IsProblem(err error) bool {
	var p *Problem
	return errors.As(err, &p)
}

// Message is a message to compose. Addresses may carry a display name
// ("Ann <ann@example.com>").
type Message struct {
	From        string
	To          []string
	Cc          []string
	Bcc         []string
	Subject     string
	Body        string // the plain-text body, and the text alternative when HTML is set
	HTML        string // optional HTML body; Build emits multipart/alternative when set
	Attachments []Attachment
	InReplyTo   string
	References  string
}

// Attachment is a file carried by a message. Build needs Bytes; a parsed
// attachment carries Bytes plus the Size and SHA256 computed from them, so a
// preview can show name, type, size and hash without holding the content.
type Attachment struct {
	Name   string
	MIME   string
	Size   int
	SHA256 string // lowercase hex of Bytes
	Bytes  []byte
}

// MaxAttachments bounds the attachments in one message.
const MaxAttachments = 20

// Build composes an RFC822 message. With no HTML and no attachments the output
// is a single quoted-printable text/plain part, byte-identical to what moose
// has always sent. HTML adds multipart/alternative (text first, then HTML);
// attachments wrap the body in multipart/mixed. Boundaries derive from the
// content, so the same Message and time always give the same bytes.
func Build(m Message, now time.Time) ([]byte, error) {
	from, err := parseOne("From", m.From)
	if err != nil {
		return nil, err
	}
	var hdr bytes.Buffer
	put := func(k, v string) { fmt.Fprintf(&hdr, "%s: %s\r\n", k, v) }
	put("From", from.String())
	total := 0
	for _, l := range []struct {
		name string
		in   []string
	}{{"To", m.To}, {"Cc", m.Cc}, {"Bcc", m.Bcc}} {
		list, err := parseList(l.name, l.in)
		if err != nil {
			return nil, err
		}
		total += len(list)
		if len(list) > 0 {
			parts := make([]string, len(list))
			for i, a := range list {
				parts[i] = a.String()
			}
			put(l.name, strings.Join(parts, ", "))
		}
	}
	if total == 0 {
		return nil, problemf("the draft has no recipients; add at least one in to, cc or bcc")
	}
	if total > MaxRecipients {
		return nil, problemf("the draft has %d recipients; the limit is %d", total, MaxRecipients)
	}
	if err := noControl("subject", m.Subject, false); err != nil {
		return nil, err
	}
	put("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	put("Date", now.UTC().Format(time.RFC1123Z))
	for _, h := range []struct{ k, v string }{{"In-Reply-To", m.InReplyTo}, {"References", m.References}} {
		if h.v == "" {
			continue
		}
		if err := noControl(strings.ToLower(h.k), h.v, false); err != nil {
			return nil, err
		}
		put(h.k, h.v)
	}
	put("MIME-Version", "1.0")
	for _, f := range []struct{ what, s string }{{"body", m.Body}, {"HTML body", m.HTML}} {
		if !utf8.ValidString(f.s) {
			return nil, problemf("the %s is not valid UTF-8 text", f.what)
		}
		if strings.ContainsRune(f.s, 0) {
			return nil, problemf("the %s contains a NUL character", f.what)
		}
	}
	if m.HTML != "" && strings.TrimSpace(m.Body) == "" {
		return nil, problemf("an HTML body needs a plain-text alternative in the body")
	}
	if m.HTML != "" {
		if err := CheckHTML(m.HTML, nil); err != nil {
			return nil, err
		}
	}
	if len(m.Attachments) > MaxAttachments {
		return nil, problemf("the draft has %d attachments; the limit is %d", len(m.Attachments), MaxAttachments)
	}
	body, err := buildBody(m)
	if err != nil {
		return nil, err
	}
	out := append(hdr.Bytes(), body...)
	if len(out) > MaxRaw {
		return nil, problemf("the message would be %d bytes; the limit is %d KB", len(out), MaxRaw>>10)
	}
	return out, nil
}

// qp encodes s as quoted-printable.
func qp(s string) (string, error) {
	var b bytes.Buffer
	w := quotedprintable.NewWriter(&b)
	if _, err := w.Write([]byte(s)); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

func textPart(ctype, s string) (string, error) {
	enc, err := qp(s)
	if err != nil {
		return "", err
	}
	return "Content-Type: " + ctype + "; charset=\"UTF-8\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" + enc, nil
}

// buildBody returns the Content-* headers, the blank line and the body.
func buildBody(m Message) ([]byte, error) {
	if m.HTML == "" && len(m.Attachments) == 0 {
		t, err := textPart("text/plain", m.Body)
		if err != nil {
			return nil, err
		}
		return []byte(t), nil
	}
	h := sha256.New()
	fmt.Fprintf(h, "%q\x00%q", m.Body, m.HTML)
	for _, a := range m.Attachments {
		fmt.Fprintf(h, "\x00%q\x00%q\x00%x", a.Name, a.MIME, sha256.Sum256(a.Bytes))
	}
	seed := hex.EncodeToString(h.Sum(nil))[:16]

	// inner is the text, or the text and HTML alternatives, as headers+body.
	inner, err := textPart("text/plain", m.Body)
	if err != nil {
		return nil, err
	}
	if m.HTML != "" {
		alt := "moose-alt-" + seed
		htmlPart, err := textPart("text/html", m.HTML)
		if err != nil {
			return nil, err
		}
		inner = "Content-Type: multipart/alternative; boundary=\"" + alt + "\"\r\n\r\n" +
			"--" + alt + "\r\n" + inner + "\r\n--" + alt + "\r\n" + htmlPart + "\r\n--" + alt + "--\r\n"
	}
	if len(m.Attachments) == 0 {
		return []byte(inner), nil
	}
	mix := "moose-mix-" + seed
	var b strings.Builder
	b.WriteString("Content-Type: multipart/mixed; boundary=\"" + mix + "\"\r\n\r\n")
	b.WriteString("--" + mix + "\r\n" + inner + "\r\n")
	for _, a := range m.Attachments {
		if err := noControl("attachment name", a.Name, false); err != nil {
			return nil, err
		}
		if strings.TrimSpace(a.Name) == "" {
			return nil, problemf("an attachment has no name")
		}
		mt := a.MIME
		if mt == "" {
			mt = "application/octet-stream"
		}
		pm, params, err := mime.ParseMediaType(mt)
		if err != nil || strings.HasPrefix(pm, "multipart/") {
			return nil, problemf("attachment %q has an invalid type %q", clip(a.Name), clip(mt))
		}
		params["name"] = a.Name
		b.WriteString("--" + mix + "\r\n")
		b.WriteString("Content-Type: " + mime.FormatMediaType(pm, params) + "\r\n")
		b.WriteString("Content-Disposition: " + mime.FormatMediaType("attachment", map[string]string{"filename": a.Name}) + "\r\n")
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		enc := base64.StdEncoding.EncodeToString(a.Bytes)
		for len(enc) > 76 {
			b.WriteString(enc[:76] + "\r\n")
			enc = enc[76:]
		}
		b.WriteString(enc + "\r\n")
	}
	b.WriteString("--" + mix + "--\r\n")
	return []byte(b.String()), nil
}

func noControl(what, s string, allowNewline bool) error {
	for _, r := range s {
		if r == '\n' && allowNewline {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return problemf("the %s contains a control character", what)
		}
	}
	return nil
}

func parseOne(what, s string) (mail.Address, error) {
	if err := noControl(what, s, false); err != nil {
		return mail.Address{}, err
	}
	a, err := mail.ParseAddress(strings.TrimSpace(s))
	if err != nil {
		return mail.Address{}, problemf("%s %q is not a valid email address", what, clip(s))
	}
	return *a, nil
}

func parseList(what string, in []string) ([]mail.Address, error) {
	var out []mail.Address
	for _, s := range in {
		if strings.TrimSpace(s) == "" {
			continue
		}
		a, err := parseOne(what, s)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func clip(s string) string {
	if len(s) > 60 {
		return strings.ToValidUTF8(s[:60], "") + "..."
	}
	return s
}

// Parsed is a message read back from RFC822 bytes.
type Parsed struct {
	From        mail.Address
	To, Cc      []mail.Address
	Bcc         []mail.Address
	Subject     string
	Body        string // decoded, with \n line endings
	HTML        string // decoded text/html alternative, "" when absent
	Attachments []Attachment
	InReplyTo   string
	References  string
	MessageID   string
}

// Recipients returns every distinct recipient address (To, Cc and Bcc),
// lowercased and sorted.
func (p Parsed) Recipients() []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range [][]mail.Address{p.To, p.Cc, p.Bcc} {
		for _, a := range l {
			addr := strings.ToLower(strings.TrimSpace(a.Address))
			if addr != "" && !seen[addr] {
				seen[addr] = true
				out = append(out, addr)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Compose turns a Parsed message back into a Message for rebuilding (a draft
// update starts from the parse of the current draft).
func (p Parsed) Compose() Message {
	str := func(l []mail.Address) []string {
		out := make([]string, len(l))
		for i, a := range l {
			out[i] = a.String()
		}
		return out
	}
	return Message{From: p.From.String(), To: str(p.To), Cc: str(p.Cc), Bcc: str(p.Bcc), Subject: p.Subject,
		Body: p.Body, HTML: p.HTML, Attachments: p.Attachments, InReplyTo: p.InReplyTo, References: p.References}
}

// allowedHeaders are the only headers a sendable message may carry. Anything
// else could change who sees or answers the mail without appearing in the
// approval preview.
var allowedHeaders = map[string]bool{
	"From": true, "To": true, "Cc": true, "Bcc": true, "Subject": true, "Date": true,
	"Message-Id": true, "In-Reply-To": true, "References": true,
	"Mime-Version": true, "Content-Type": true, "Content-Transfer-Encoding": true,
}

var singleHeaders = []string{"From", "To", "Cc", "Bcc", "Subject", "Date", "Message-Id", "In-Reply-To", "References", "Mime-Version", "Content-Type", "Content-Transfer-Encoding"}

// Parse reads raw and enforces the plain-text rule: a single text/plain body
// with no attachments and no multipart structure. A message that breaks the
// rule returns a *Problem naming what to remove. Every send step uses Parse
// until its tool surface supports HTML and attachments.
func Parse(raw []byte) (Parsed, error) { return parse(raw, false) }

// ParseMultipart reads the shapes Build emits: text/plain alone, text plus an
// HTML alternative, and either one inside multipart/mixed with attachments.
// Any other structure is a *Problem.
func ParseMultipart(raw []byte) (Parsed, error) { return parse(raw, true) }

// ParseSendable is what every send step reads with: ParseMultipart, plus the
// rules moose applies before it sends. It refuses attachments until the
// attachment tools exist, and it re-runs CheckHTML, so an HTML draft edited
// in the mailbox cannot slip past the allow-list.
func ParseSendable(raw []byte) (Parsed, error) {
	p, err := ParseMultipart(raw)
	if err != nil {
		return Parsed{}, err
	}
	if n := len(p.Attachments); n > 0 {
		return Parsed{}, problemf("draft has %d attachment%s; remove %s, moose cannot send attachments yet", n, plural(n), pronoun(n))
	}
	if p.HTML != "" {
		if err := CheckHTML(p.HTML, nil); err != nil {
			return Parsed{}, err
		}
	}
	return p, nil
}

func parse(raw []byte, multi bool) (Parsed, error) {
	if len(raw) > MaxRaw {
		return Parsed{}, problemf("the draft is %d bytes; the limit is %d KB", len(raw), MaxRaw>>10)
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Parsed{}, problemf("the draft is not a valid RFC822 message: %v", err)
	}
	var names []string
	for k := range msg.Header {
		if !allowedHeaders[textproto.CanonicalMIMEHeaderKey(k)] {
			names = append(names, k)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return Parsed{}, problemf("the draft has header %s, which moose does not send; remove it (allowed: From, To, Cc, Bcc, Subject, Date, Message-ID, In-Reply-To, References)", names[0])
	}
	for _, k := range singleHeaders {
		if len(msg.Header[k]) > 1 {
			return Parsed{}, problemf("the draft has more than one %s header", k)
		}
	}
	var p Parsed
	p.MessageID = strings.TrimSpace(msg.Header.Get("Message-Id"))
	p.InReplyTo = strings.TrimSpace(msg.Header.Get("In-Reply-To"))
	p.References = strings.TrimSpace(msg.Header.Get("References"))

	from, err := mail.ParseAddressList(msg.Header.Get("From"))
	if err != nil || len(from) != 1 {
		return Parsed{}, problemf("the draft needs exactly one From address")
	}
	p.From = *from[0]
	for _, f := range []struct {
		name string
		dst  *[]mail.Address
	}{{"To", &p.To}, {"Cc", &p.Cc}, {"Bcc", &p.Bcc}} {
		v := strings.TrimSpace(msg.Header.Get(f.name))
		if v == "" {
			continue
		}
		list, err := mail.ParseAddressList(v)
		if err != nil {
			return Parsed{}, problemf("the %s header is not a valid address list", f.name)
		}
		for _, a := range list {
			*f.dst = append(*f.dst, *a)
		}
	}
	if n := len(p.To) + len(p.Cc) + len(p.Bcc); n == 0 {
		return Parsed{}, problemf("the draft has no recipients; add at least one in to, cc or bcc")
	} else if n > MaxRecipients {
		return Parsed{}, problemf("the draft has %d recipients; the limit is %d", n, MaxRecipients)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		return Parsed{}, problemf("the subject is not valid encoded text")
	}
	if err := noControl("subject", subject, false); err != nil {
		return Parsed{}, err
	}
	p.Subject = subject

	if multi {
		if err := readMultipart(msg, &p); err != nil {
			return Parsed{}, err
		}
		return p, nil
	}
	body, err := plainBody(msg)
	if err != nil {
		return Parsed{}, err
	}
	p.Body = body
	return p, nil
}

func parseCT(ct string) (string, map[string]string, error) {
	if strings.TrimSpace(ct) == "" {
		return "text/plain", map[string]string{}, nil
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return "", nil, problemf("the draft's Content-Type is not valid")
	}
	return mt, params, nil
}

// readMultipart fills p.Body, p.HTML and p.Attachments from the accepted
// shapes: text | alternative(text, html) | mixed(text-or-alternative, files...).
func readMultipart(msg *mail.Message, p *Parsed) error {
	mt, params, err := parseCT(msg.Header.Get("Content-Type"))
	if err != nil {
		return err
	}
	cte := msg.Header.Get("Content-Transfer-Encoding")
	switch mt {
	case "multipart/mixed":
		return readMixed(msg.Body, params["boundary"], p)
	case "multipart/alternative":
		return readAlternative(msg.Body, params["boundary"], p)
	case "text/plain":
		t, err := decodeText(mt, params, cte, msg.Body)
		if err != nil {
			return err
		}
		p.Body = t
		return nil
	case "text/html":
		return problemf("the draft is HTML only; add a plain-text alternative (multipart/alternative with text first)")
	default:
		return problemf("the draft is %s; moose sends text/plain, multipart/alternative or multipart/mixed only", clip(mt))
	}
}

func nextParts(r io.Reader, boundary string) ([]*multipart.Part, [][]byte, error) {
	if boundary == "" {
		return nil, nil, problemf("the draft has a multipart body with no boundary")
	}
	mr := multipart.NewReader(io.LimitReader(r, MaxRaw+1), boundary)
	var parts []*multipart.Part
	var bodies [][]byte
	for {
		part, err := mr.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, problemf("the draft's multipart body is malformed: %v", err)
		}
		b, err := io.ReadAll(io.LimitReader(part, MaxRaw+1))
		if err != nil {
			return nil, nil, problemf("the draft's multipart body is malformed: %v", err)
		}
		parts = append(parts, part)
		bodies = append(bodies, b)
		if len(parts) > MaxAttachments+4 {
			return nil, nil, problemf("the draft has too many parts")
		}
	}
	return parts, bodies, nil
}

func readAlternative(r io.Reader, boundary string, p *Parsed) error {
	parts, bodies, err := nextParts(r, boundary)
	if err != nil {
		return err
	}
	if len(parts) != 2 {
		return problemf("a multipart/alternative body must be one text/plain part then one text/html part, not %d parts", len(parts))
	}
	for i, want := range []string{"text/plain", "text/html"} {
		mt, params, err := parseCT(parts[i].Header.Get("Content-Type"))
		if err != nil {
			return err
		}
		if mt != want {
			return problemf("a multipart/alternative body must be text/plain then text/html; part %d is %s", i+1, mt)
		}
		t, err := decodeText(mt, params, parts[i].Header.Get("Content-Transfer-Encoding"), bytes.NewReader(bodies[i]))
		if err != nil {
			return err
		}
		if i == 0 {
			p.Body = t
		} else {
			p.HTML = t
		}
	}
	return nil
}

func readMixed(r io.Reader, boundary string, p *Parsed) error {
	parts, bodies, err := nextParts(r, boundary)
	if err != nil {
		return err
	}
	if len(parts) < 2 {
		return problemf("a multipart/mixed body needs a text part and at least one attachment")
	}
	if len(parts)-1 > MaxAttachments {
		return problemf("the draft has %d attachments; the limit is %d", len(parts)-1, MaxAttachments)
	}
	mt, params, err := parseCT(parts[0].Header.Get("Content-Type"))
	if err != nil {
		return err
	}
	switch mt {
	case "multipart/alternative":
		if err := readAlternative(bytes.NewReader(bodies[0]), params["boundary"], p); err != nil {
			return err
		}
	case "text/plain":
		t, err := decodeText(mt, params, parts[0].Header.Get("Content-Transfer-Encoding"), bytes.NewReader(bodies[0]))
		if err != nil {
			return err
		}
		p.Body = t
	default:
		return problemf("the first part of a multipart/mixed body must be text/plain or multipart/alternative, not %s", mt)
	}
	for i := 1; i < len(parts); i++ {
		h := parts[i].Header
		amt, aparams, err := parseCT(h.Get("Content-Type"))
		if err != nil {
			return err
		}
		if strings.HasPrefix(amt, "multipart/") {
			return problemf("attachments cannot be nested multipart parts")
		}
		disp, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
		name := dparams["filename"]
		if name == "" {
			name = aparams["name"]
		}
		if disp != "attachment" || name == "" {
			return problemf("part %d of the draft is not an attachment with a file name", i+1)
		}
		var data []byte
		switch cte := strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding"))); cte {
		case "base64":
			data, err = io.ReadAll(base64.NewDecoder(base64.StdEncoding, newlineStripper{bytes.NewReader(bodies[i])}))
			if err != nil {
				return problemf("attachment %q is not valid base64", clip(name))
			}
		case "", "7bit", "8bit", "binary":
			data = bodies[i]
		case "quoted-printable":
			data, err = io.ReadAll(quotedprintable.NewReader(bytes.NewReader(bodies[i])))
			if err != nil {
				return problemf("attachment %q is not valid quoted-printable", clip(name))
			}
		default:
			return problemf("attachment %q uses transfer encoding %q, which moose does not send", clip(name), cte)
		}
		sum := sha256.Sum256(data)
		p.Attachments = append(p.Attachments, Attachment{Name: name, MIME: amt, Size: len(data), SHA256: hex.EncodeToString(sum[:]), Bytes: data})
	}
	return nil
}

// plainBody returns the decoded text of a single text/plain part, or a Problem
// that says what the draft contains instead.
func plainBody(msg *mail.Message) (string, error) {
	ct := msg.Header.Get("Content-Type")
	mt, params := "text/plain", map[string]string{}
	if strings.TrimSpace(ct) != "" {
		var err error
		if mt, params, err = mime.ParseMediaType(ct); err != nil {
			return "", problemf("the draft's Content-Type is not valid")
		}
	}
	switch {
	case strings.HasPrefix(mt, "multipart/"):
		n := countAttachments(msg.Body, params["boundary"], 0)
		if n > 0 {
			return "", problemf("draft has %d attachment%s; remove %s, the PoC sends plain text only", n, plural(n), pronoun(n))
		}
		return "", problemf("the draft is %s; the PoC sends one plain-text body only, so rewrite it as plain text with no HTML alternative", mt)
	case mt == "text/html":
		return "", problemf("the draft is HTML only; the PoC sends plain text only, so rewrite the body as plain text")
	case mt != "text/plain":
		return "", problemf("the draft body is %s; the PoC sends plain text only", mt)
	}
	return decodeText(mt, params, msg.Header.Get("Content-Transfer-Encoding"), msg.Body)
}

// decodeText decodes one text part to UTF-8 with \n line endings.
func decodeText(mt string, params map[string]string, cteHeader string, body io.Reader) (string, error) {
	var r io.Reader = io.LimitReader(body, MaxRaw+1)
	switch cte := strings.ToLower(strings.TrimSpace(cteHeader)); cte {
	case "", "7bit", "8bit", "binary":
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, newlineStripper{r})
	default:
		return "", problemf("the draft uses transfer encoding %q, which moose does not send", cte)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return "", problemf("the draft body could not be decoded: %v", err)
	}
	switch cs := strings.ToLower(params["charset"]); cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
	case "iso-8859-1", "latin1", "iso8859-1":
		rs := make([]rune, len(b))
		for i, c := range b {
			rs[i] = rune(c)
		}
		b = []byte(string(rs))
	default:
		return "", problemf("the draft body is in charset %q; rewrite it as UTF-8", cs)
	}
	if !utf8.Valid(b) {
		return "", problemf("the draft body is not valid UTF-8 text")
	}
	s := strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\r", "\n")
	if strings.ContainsRune(s, 0) {
		return "", problemf("the draft body contains a NUL character")
	}
	return s, nil
}

type newlineStripper struct{ r io.Reader }

func (n newlineStripper) Read(p []byte) (int, error) {
	m, err := n.r.Read(p)
	out := p[:0]
	for _, c := range p[:m] {
		if c != '\r' && c != '\n' {
			out = append(out, c)
		}
	}
	return len(out), err
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func pronoun(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// countAttachments walks a multipart body and counts the parts that are
// attachments: a filename, or a disposition of attachment. It reads at most
// MaxRaw bytes and goes at most four levels deep.
func countAttachments(r io.Reader, boundary string, depth int) int {
	if boundary == "" || depth > 4 {
		return 0
	}
	mr := multipart.NewReader(io.LimitReader(r, MaxRaw), boundary)
	n := 0
	for {
		part, err := mr.NextRawPart()
		if err != nil {
			return n
		}
		disp, dparams, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		mt, params, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		switch {
		case strings.HasPrefix(mt, "multipart/"):
			n += countAttachments(part, params["boundary"], depth+1)
		case disp == "attachment" || dparams["filename"] != "" || params["name"] != "":
			n++
		}
	}
}

// SemanticDiff compares the fields a re-serialising provider must preserve:
// From, the To, Cc and Bcc address sets (case-insensitive, order-insensitive),
// the subject and the decoded text body. It returns a description of every
// difference, or "" when the messages agree. Display names, other headers, the
// transfer encoding, line-ending style and trailing whitespace are ignored.
// The description names fields only and never quotes content.
func SemanticDiff(want, got Parsed) string {
	var diffs []string
	if !strings.EqualFold(strings.TrimSpace(want.From.Address), strings.TrimSpace(got.From.Address)) {
		diffs = append(diffs, "from differs")
	}
	for _, l := range []struct {
		name string
		a, b []mail.Address
	}{{"to", want.To, got.To}, {"cc", want.Cc, got.Cc}, {"bcc", want.Bcc, got.Bcc}} {
		if strings.Join(addrKeys(l.a), ",") != strings.Join(addrKeys(l.b), ",") {
			diffs = append(diffs, l.name+" differs")
		}
	}
	if strings.TrimSpace(want.Subject) != strings.TrimSpace(got.Subject) {
		diffs = append(diffs, "subject differs")
	}
	if normalizeBody(want.Body) != normalizeBody(got.Body) {
		diffs = append(diffs, "body differs")
	}
	if normalizeBody(want.HTML) != normalizeBody(got.HTML) {
		diffs = append(diffs, "html differs")
	}
	if attachmentKeys(want.Attachments) != attachmentKeys(got.Attachments) {
		diffs = append(diffs, "attachments differ")
	}
	return strings.Join(diffs, "; ")
}

func addrKeys(in []mail.Address) []string {
	out := make([]string, 0, len(in))
	for _, a := range in {
		out = append(out, strings.ToLower(strings.TrimSpace(a.Address)))
	}
	sort.Strings(out)
	return out
}

func normalizeBody(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// attachmentKeys is the order-insensitive identity of a set of attachments:
// name, type and content hash. Bytes are compared through the hash.
func attachmentKeys(in []Attachment) string {
	keys := make([]string, 0, len(in))
	for _, a := range in {
		sum := a.SHA256
		if sum == "" {
			h := sha256.Sum256(a.Bytes)
			sum = hex.EncodeToString(h[:])
		}
		keys = append(keys, a.Name+"|"+strings.ToLower(a.MIME)+"|"+sum)
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}
