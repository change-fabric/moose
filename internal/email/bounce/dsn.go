// Package bounce reads delivery-failure notices (RFC 3464 delivery status
// notifications and Mailer-Daemon text bounces) and decides whether one proves
// that a given sent message bounced. It is provider-neutral and pure: a
// provider fetches candidate notices, this package judges them. Nothing is
// stored; only the verdict fields come back.
package bounce

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// State is what a notice proves about one sent message.
type State string

const (
	// StateNone means the notice proves nothing about the message.
	StateNone State = ""
	// StateBounced means permanent failure: Action failed, status 5.x.x where
	// one is supplied.
	StateBounced State = "bounced"
	// StateDelayed means the provider is still trying (Action delayed or 4.x.x).
	// It is never a bounce.
	StateDelayed State = "delayed"
)

// Outcome is the verdict for one message.
type Outcome struct {
	MessageID  string `json:"message_id"`
	State      State  `json:"state"`
	Recipient  string `json:"recipient,omitempty"`
	Action     string `json:"action,omitempty"`
	Status     string `json:"status,omitempty"`
	Diagnostic string `json:"diagnostic,omitempty"`
}

// Finder is implemented by providers that can look for delivery-failure
// notices. since is the earliest send time among messageIDs; a notice dated
// before it is never a match. Only messages with a bounced or delayed verdict
// are returned.
type Finder interface {
	FindBounces(ctx context.Context, since time.Time, messageIDs []string) ([]Outcome, error)
}

const maxDiagnostic = 300

var (
	statusRE = regexp.MustCompile(`^([245])\.\d{1,3}\.\d{1,3}$`)
	// A text bounce quotes the original headers; the id must sit on its own
	// header line, not inside prose.
	textIDRE   = regexp.MustCompile(`(?im)^Message-ID:[ \t]*(<[^>\r\n]+>)[ \t]*\r?$`)
	textCodeRE = regexp.MustCompile(`\b5\.\d{1,3}\.\d{1,3}\b`)
	// quotedStartRE marks where a text notice starts quoting the original: a
	// marker line or the first original header. Codes before it are the notice's.
	quotedStartRE = regexp.MustCompile(`(?im)^(?:-+.*(?:original|forwarded).*|.*message follows.*|(?:From|To|Cc|Subject|Date|Message-ID):.*)$`)
)

// NormalizeID strips whitespace and one pair of angle brackets.
func NormalizeID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.TrimPrefix(id, "<")
	id = strings.TrimSuffix(id, ">")
	return strings.TrimSpace(id)
}

// IsDaemon reports whether an address is a mailer-daemon or postmaster.
func IsDaemon(from string) bool {
	a, err := mail.ParseAddress(from)
	if err != nil {
		return false
	}
	local := strings.ToLower(a.Address)
	if i := strings.LastIndex(local, "@"); i >= 0 {
		local = local[:i]
	}
	return local == "mailer-daemon" || local == "postmaster"
}

// Evaluate judges one raw notice against one sent message. A notice counts
// only when all hold: it is a multipart/report delivery-status (or, for a text
// bounce, comes from a mailer-daemon or postmaster); the original Message-ID
// in its report part (or, for a text bounce, on a header line of the quoted
// original) equals messageID; it is dated at or after sentAt; and the action is
// failed with a 5.x.x status where one is supplied.
func Evaluate(raw []byte, messageID string, sentAt time.Time) Outcome {
	out := Outcome{MessageID: messageID}
	want := NormalizeID(messageID)
	if want == "" {
		return out
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return out
	}
	date, err := msg.Header.Date()
	if err != nil || date.Before(sentAt.Truncate(time.Second).Add(-SendSkew)) {
		return out
	}
	daemon := IsDaemon(msg.Header.Get("From"))
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err == nil && mt == "multipart/report" && strings.EqualFold(params["report-type"], "delivery-status") {
		body, err := io.ReadAll(io.LimitReader(msg.Body, maxRaw))
		if err != nil {
			return out
		}
		return fromReport(out, params["boundary"], body, want)
	}
	if !daemon {
		return out
	}
	return fromText(out, msg, want)
}

// MaxNotice is the largest delivery-failure notice read or judged. A notice
// can carry the whole original message, so it is far larger than a draft.
const MaxNotice = 4 << 20

const maxRaw = MaxNotice

// SendSkew is how far before the recorded send time a notice's Date may fall
// and still count. Date headers have whole-second precision and the ledger
// records the send time after the provider call returns, so an immediate
// bounce can be dated slightly before it.
const SendSkew = 2 * time.Minute

type recipient struct{ final, action, status, diag string }

type report struct {
	recipients []recipient
	ids        []string
}

func fromReport(out Outcome, boundary string, body []byte, want string) Outcome {
	var r report
	walk(boundary, body, &r, 0)
	matched := false
	for _, id := range r.ids {
		if NormalizeID(id) == want {
			matched = true
		}
	}
	if !matched {
		return out
	}
	var delayed *recipient
	for i := range r.recipients {
		rc := r.recipients[i]
		switch classify(rc) {
		case StateBounced:
			return fill(out, StateBounced, rc)
		case StateDelayed:
			if delayed == nil {
				delayed = &r.recipients[i]
			}
		}
	}
	if delayed != nil {
		return fill(out, StateDelayed, *delayed)
	}
	return out
}

// classify applies the action and status rules to one recipient block.
func classify(rc recipient) State {
	class := ""
	if rc.status != "" {
		m := statusRE.FindStringSubmatch(rc.status)
		if m == nil {
			return StateNone
		}
		class = m[1]
	}
	switch strings.ToLower(rc.action) {
	case "failed":
		if class == "" || class == "5" {
			return StateBounced
		}
		if class == "4" {
			return StateDelayed
		}
	case "delayed":
		if class != "5" {
			return StateDelayed
		}
	}
	return StateNone
}

func fill(out Outcome, st State, rc recipient) Outcome {
	out.State, out.Recipient, out.Action, out.Status = st, clean(rc.final, 200), strings.ToLower(rc.action), rc.status
	out.Diagnostic = clean(rc.diag, maxDiagnostic)
	return out
}

func clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "")
	}
	return s
}

// walk reads the parts of a multipart body, depth-limited.
func walk(boundary string, body []byte, r *report, depth int) {
	if boundary == "" || depth > 4 {
		return
	}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		p, err := mr.NextRawPart()
		if err != nil {
			return
		}
		data, err := io.ReadAll(io.LimitReader(decodePart(p), maxRaw))
		if err != nil {
			continue
		}
		mt, params, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		switch {
		case mt == "message/delivery-status":
			readStatus(data, r)
		case mt == "message/rfc822", mt == "text/rfc822-headers":
			if h, err := textproto.NewReader(bufioReader(data)).ReadMIMEHeader(); h != nil && (err == nil || err == io.EOF) {
				if id := h.Get("Message-Id"); id != "" {
					r.ids = append(r.ids, id)
				}
			}
		case strings.HasPrefix(mt, "multipart/"):
			walk(params["boundary"], data, r, depth+1)
		}
	}
}

func decodePart(p *multipart.Part) io.Reader {
	switch strings.ToLower(p.Header.Get("Content-Transfer-Encoding")) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, p)
	case "quoted-printable":
		return quotedprintable.NewReader(p)
	}
	return p
}

// readStatus parses the header blocks of a message/delivery-status part: one
// per-message block, then one block per recipient.
func readStatus(data []byte, r *report) {
	tr := textproto.NewReader(bufioReader(data))
	for {
		h, err := tr.ReadMIMEHeader()
		if len(h) > 0 && (h.Get("Action") != "" || h.Get("Final-Recipient") != "") {
			r.recipients = append(r.recipients, recipient{
				final:  addrValue(h.Get("Final-Recipient")),
				action: strings.TrimSpace(h.Get("Action")),
				status: strings.TrimSpace(h.Get("Status")),
				diag:   h.Get("Diagnostic-Code"),
			})
		}
		if err != nil {
			return
		}
	}
}

// addrValue drops the "rfc822;" address-type prefix.
func addrValue(v string) string {
	if i := strings.Index(v, ";"); i >= 0 {
		v = v[i+1:]
	}
	return strings.TrimSpace(v)
}

// fromText judges a Mailer-Daemon bounce with no report part. It needs an
// exact Message-ID header line in the quoted original and a permanent 5.x.x
// code in the text. A body that merely mentions the id is not a bounce.
func fromText(out Outcome, msg *mail.Message, want string) Outcome {
	body, err := io.ReadAll(io.LimitReader(msg.Body, maxRaw))
	if err != nil {
		return out
	}
	if strings.EqualFold(msg.Header.Get("Content-Transfer-Encoding"), "quoted-printable") {
		if b, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(body))); err == nil {
			body = b
		}
	}
	if strings.EqualFold(strings.TrimSpace(msg.Header.Get("Content-Transfer-Encoding")), "base64") {
		if b, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, newlineStripper{bytes.NewReader(body)})); err == nil {
			body = b
		}
	}
	found := false
	for _, m := range textIDRE.FindAllSubmatch(body, -1) {
		if NormalizeID(string(m[1])) == want {
			found = true
		}
	}
	notice := body
	if loc := quotedStartRE.FindIndex(body); loc != nil {
		notice = body[:loc[0]]
	}
	code := textCodeRE.Find(notice)
	if !found || code == nil {
		return out
	}
	out.State, out.Action, out.Status = StateBounced, "failed", string(code)
	out.Diagnostic = clean(firstLineWith(notice, code), maxDiagnostic)
	return out
}

func firstLineWith(body, code []byte) string {
	for _, l := range bytes.Split(body, []byte("\n")) {
		if bytes.Contains(l, code) {
			return string(l)
		}
	}
	return ""
}

// newlineStripper drops CR and LF so the base64 decoder accepts wrapped lines.
type newlineStripper struct{ r io.Reader }

func (n newlineStripper) Read(p []byte) (int, error) {
	c, err := n.r.Read(p)
	j := 0
	for i := 0; i < c; i++ {
		if p[i] != '\r' && p[i] != '\n' {
			p[j] = p[i]
			j++
		}
	}
	return j, err
}
