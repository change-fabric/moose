package mailmsg

import (
	"strings"
	"testing"
	"time"
)

func TestAppendTextSignature(t *testing.T) {
	got := AppendTextSignature("Hi Ann,\nsee you.\n", "Pat\nACME")
	if want := "Hi Ann,\nsee you.\n\n-- \nPat\nACME"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if again := AppendTextSignature(got, "Pat\nACME"); again != got {
		t.Errorf("second append changed the body: %q", again)
	}
	if again := AppendTextSignature(strings.ReplaceAll(got, "\n", "\r\n")+"\r\n", "Pat\nACME"); strings.Count(again, "-- ") != 1 {
		t.Errorf("a CRLF round trip doubled the signature: %q", again)
	}
	if got := AppendTextSignature("", "Pat"); got != "\n\n-- \nPat" {
		t.Errorf("empty body: %q", got)
	}
}

func TestAppendHTMLSignatureEscapesAndStaysInThePart(t *testing.T) {
	const sig = "Pat <ops> & co\nACME"
	const block = "<br><br>-- <br>Pat &lt;ops&gt; &amp; co<br>ACME"
	if got := AppendHTMLSignature("<p>Hi</p>\n", sig); got != "<p>Hi</p>"+block {
		t.Fatalf("fragment: %q", got)
	}
	doc := "<html><body><p>Hi</p></body></html>"
	got := AppendHTMLSignature(doc, sig)
	if want := "<html><body><p>Hi</p>" + block + "</body></html>"; got != want {
		t.Fatalf("document: %q, want %q", got, want)
	}
	if again := AppendHTMLSignature(got, sig); again != got {
		t.Errorf("second append changed the html: %q", again)
	}
	if err := CheckHTML(got, nil); err != nil {
		t.Errorf("signed html fails the allow-list: %v", err)
	}
}

func TestWithSignatureEmptyLeavesMessageAlone(t *testing.T) {
	m := Message{Body: "b", HTML: "<p>h</p>"}
	for _, sig := range []string{"", "  \n"} {
		if got := WithSignature(m, sig); got.Body != m.Body || got.HTML != m.HTML {
			t.Errorf("sig %q changed the message: %+v", sig, got)
		}
	}
	got := WithSignature(Message{Body: "b"}, "Pat")
	if got.Body != "b\n\n-- \nPat" || got.HTML != "" {
		t.Errorf("text-only message: %+v", got)
	}
	got = WithSignature(m, "Pat")
	if !strings.HasSuffix(got.HTML, "-- <br>Pat") || !strings.HasSuffix(got.Body, "-- \nPat") {
		t.Errorf("both parts: %+v", got)
	}
}

func TestAppendHTMLSignatureKeepsByteOffsets(t *testing.T) {
	// "İ" lowercases to a string of another byte length; the insert point
	// must still be the real </BODY>.
	got := AppendHTMLSignature("<html><BODY>İ</BODY></html>", "Pat")
	if want := "<html><BODY>İ<br><br>-- <br>Pat</BODY></html>"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSignatureDoesNotStandInForAMissingTextAlternative(t *testing.T) {
	for _, body := range []string{"", "  \n"} {
		m := WithSignature(Message{From: "a@x.com", To: []string{"b@x.com"}, Subject: "s", Body: body, HTML: "<p>hi</p>"}, "Pat")
		if m.Body != body {
			t.Errorf("body %q became %q", body, m.Body)
		}
		if _, err := Build(m, time.Unix(0, 0)); err == nil {
			t.Errorf("body %q: an HTML-only message with a signature was built", body)
		}
	}
}
