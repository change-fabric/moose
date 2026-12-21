package mailmsg

import (
	"html"
	"strings"
)

// SignatureDelimiter opens a plain-text signature (RFC 3676 section 4.3).
const SignatureDelimiter = "-- \n"

// WithSignature returns m with the account signature sig appended to its
// plain-text body and, when it has one, its HTML body. An empty sig leaves m
// unchanged, so a message from an account without a signature is built byte
// for byte as before. A body that already ends with the signature block is
// left alone, so rebuilding an updated draft does not add it twice.
func WithSignature(m Message, sig string) Message {
	if strings.TrimSpace(sig) == "" {
		return m
	}
	m.Body = AppendTextSignature(m.Body, sig)
	if m.HTML != "" {
		m.HTML = AppendHTMLSignature(m.HTML, sig)
	}
	return m
}

func textBlock(sig string) string { return "\n\n" + SignatureDelimiter + sig }

func htmlBlock(sig string) string {
	return "<br><br>-- <br>" + strings.ReplaceAll(html.EscapeString(sig), "\n", "<br>")
}

// AppendTextSignature appends "\n\n-- \n" and sig to body, unless body
// already ends with that block.
func AppendTextSignature(body, sig string) string {
	block := textBlock(sig)
	norm := strings.TrimRight(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if strings.HasSuffix(norm, block) || norm == strings.TrimPrefix(block, "\n\n") {
		return body
	}
	return strings.TrimRight(body, "\r\n") + block
}

// AppendHTMLSignature appends the escaped signature, newlines turned into
// <br>, inside the same HTML part: before the closing </body> when there is
// one, else at the end. It does nothing when the block is already there.
func AppendHTMLSignature(body, sig string) string {
	block := htmlBlock(sig)
	lower := strings.ToLower(body)
	at := strings.LastIndex(lower, "</body>")
	if at < 0 {
		if strings.HasSuffix(strings.TrimRight(body, " \t\r\n"), block) {
			return body
		}
		return strings.TrimRight(body, " \t\r\n") + block
	}
	head := strings.TrimRight(body[:at], " \t\r\n")
	if strings.HasSuffix(head, block) {
		return body
	}
	return head + block + body[at:]
}
