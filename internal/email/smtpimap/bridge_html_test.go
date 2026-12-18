package smtpimap

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// bridgeHTMLCase is one shape Proton Bridge gives an HTML-only message once
// it decrypts and re-serializes it.
type bridgeHTMLCase struct {
	name string
	raw  string
	want string // text the body must contain
}

func bridgeHTMLCases() []bridgeHTMLCase {
	hdr := func(subject string) string {
		return "From: n@qa.test\r\nTo: " + testUser + "\r\nSubject: " + subject + "\r\nMessage-ID: <" +
			strings.ReplaceAll(subject, " ", "-") + "@qa.test>\r\nMIME-Version: 1.0\r\n"
	}
	mixed := func(subject, partHdr, body string) string {
		return hdr(subject) + "Content-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n--b1\r\n" + partHdr + "\r\n" + body + "\r\n--b1--\r\n"
	}
	tables := `<html><head><style>td{font:14px Arial}</style></head><body><table role="presentation"><tr><td>` +
		`<table><tr><td style="padding:0">Your report is ready</td></tr><tr><td>View it now</td></tr></table></td></tr></table></body></html>`
	b64 := base64.StdEncoding.EncodeToString([]byte(tables))
	var wrapped strings.Builder
	for len(b64) > 76 {
		wrapped.WriteString(b64[:76] + "\r\n")
		b64 = b64[76:]
	}
	wrapped.WriteString(b64)
	cp1252 := "<p>Caf\xe9 \x93brief\x94</p>"
	return []bridgeHTMLCase{
		{"mixed html qp", mixed("mixed qp", "Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n",
			"<p>Morning=\r\n Brief</p>"), "Morning Brief"},
		{"mixed html base64", mixed("mixed b64", "Content-Type: text/html; charset=\"UTF-8\"\r\nContent-Transfer-Encoding: base64\r\n",
			wrapped.String()), "Your report is ready"},
		{"mixed html inline disposition", mixed("mixed inline",
			"Content-Type: text/html; charset=UTF-8\r\nContent-Disposition: inline\r\nContent-Transfer-Encoding: 7bit\r\n", tables), "View it now"},
		{"mixed html windows-1252", mixed("mixed cp1252", "Content-Type: text/html; charset=windows-1252\r\nContent-Transfer-Encoding: 8bit\r\n",
			cp1252), "Caf\u00e9 \u201cbrief\u201d"},
		{"mixed html uppercase type", mixed("mixed upper", "Content-Type: TEXT/HTML; CHARSET=UTF-8\r\n", tables), "Your report is ready"},
		{"mixed alternative blank text", hdr("alt blank") + "Content-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n--b1\r\n" +
			"Content-Type: multipart/alternative; boundary=\"b2\"\r\n\r\n--b2\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n \r\n" +
			"--b2\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + tables + "\r\n--b2--\r\n\r\n--b1--\r\n", "Your report is ready"},
		{"mixed html zero-font columns", mixed("mixed mjml", "Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n",
			`<div style=3D"font-size:0px;text-align:left;"><div style=3D"font-size:13px;display:inline-block;">`+
				`<table><tr><td><div style=3D"font-size:16px;">Your Morning Brief</div></td></tr></table></div></div>`), "Your Morning Brief"},
		{"single html tables only", hdr("tables only") + "Content-Type: text/html; charset=utf-8\r\n\r\n" + tables + "\r\n", "View it now"},
	}
}

// TestBridgeHTMLShapesHaveTextBody reads each shape through the normal
// structure path.
func TestBridgeHTMLShapesHaveTextBody(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	for _, tc := range bridgeHTMLCases() {
		t.Run(tc.name, func(t *testing.T) {
			id, _ := f.appendRaw("INBOX", []byte(tc.raw), nil, time.Now())
			m, err := p.GetMessage(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(m.BodyText, tc.want) {
				t.Errorf("BodyText = %q, want %q", m.BodyText, tc.want)
			}
		})
	}
}

// TestBridgeHTMLShapesHaveTextBodyOnRawFallback reads each shape through the
// BODY.PEEK[] fallback taken when Bridge sends a NIL in the body structure.
func TestBridgeHTMLShapesHaveTextBodyOnRawFallback(t *testing.T) {
	f, bp, p, _ := bridgeFixture(t)
	for _, tc := range bridgeHTMLCases() {
		t.Run(tc.name, func(t *testing.T) {
			id := appendPlain(t, f, []byte(tc.raw))
			m, err := p.GetMessage(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(m.BodyText, tc.want) {
				t.Errorf("BodyText = %q, want %q", m.BodyText, tc.want)
			}
		})
	}
	if !strings.Contains(bp.commands(), "BODY.PEEK[]") {
		t.Fatal("the raw fallback was not taken")
	}
}
