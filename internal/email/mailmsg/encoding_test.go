package mailmsg_test

import (
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/email/mailmsg"
)

// Proton Bridge re-encodes quoted-printable and drops a malformed plain part,
// so Build must emit strictly valid QP and base64 with CRLF line endings.
func TestBuildEncodingIsValidForBridge(t *testing.T) {
	long := strings.Repeat("Grüße, 你好 café ", 40) + "\nshort line\n" + strings.Repeat("x", 500) + "\n"
	m := multipartMsg()
	m.Body = long
	m.HTML = "<p>" + strings.Repeat("naïve ", 60) + "</p>\n"
	raw, err := mailmsg.Build(m, at)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	bare := strings.ReplaceAll(s, "\r\n", "")
	if strings.Contains(bare, "\n") || strings.Contains(bare, "\r") {
		t.Fatal("output has a bare CR or LF; every line ending must be CRLF")
	}
	for i, line := range strings.Split(s, "\r\n") {
		if len(line) > 78 && !strings.HasPrefix(line, "Subject:") {
			t.Fatalf("line %d is %d bytes, over the 78-byte limit: %q", i, len(line), line)
		}
	}
	for _, h := range []string{"Content-Transfer-Encoding: quoted-printable", "Content-Transfer-Encoding: base64", "multipart/alternative", "multipart/mixed"} {
		if !strings.Contains(s, h) {
			t.Fatalf("missing %q", h)
		}
	}
	p, err := mailmsg.ParseMultipart(raw)
	if err != nil {
		t.Fatal(err)
	}
	if p.Body != long || p.HTML != m.HTML {
		t.Fatal("QP round trip changed the text or HTML part")
	}
}
