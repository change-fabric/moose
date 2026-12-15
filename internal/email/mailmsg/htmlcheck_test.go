package mailmsg_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/change-fabric/moose/internal/email/mailmsg"
)

var okCids = map[string]bool{"logo": true}

// TestHTMLCheckHostileCorpus refuses every file under testdata/hostile and
// accepts the benign bodies, so the allow-list cannot drift open.
func TestHTMLCheckHostileCorpus(t *testing.T) {
	files, err := filepath.Glob("testdata/hostile/*.html")
	if err != nil || len(files) < 40 {
		t.Fatalf("corpus has %d files (err %v)", len(files), err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		err = mailmsg.CheckHTML(string(b), okCids)
		if err == nil || !mailmsg.IsProblem(err) {
			t.Errorf("%s was accepted (err %v)", filepath.Base(f), err)
		}
	}
	ok := []string{
		`<p>Hello <b>there</b>, see <a href="https://example.com/a?b=1&amp;c=2">the page</a> or <a href="mailto:a@example.com">mail me</a>.</p>`,
		`<table width="600" border="0"><tr><td colspan="2" style="color:#333;padding:4px">x</td></tr></table>`,
		`<div style="font-family:Arial,sans-serif;font-size:14px">a<br>b</div><img src="cid:logo" alt="logo" width="40">`,
		`<!DOCTYPE html><html><head></head><body><ul><li>one</li></ul></body></html>`,
	}
	for _, h := range ok {
		if err := mailmsg.CheckHTML(h, okCids); err != nil {
			t.Errorf("benign %q refused: %v", h, err)
		}
	}
}

func TestHTMLCheckNamesEachOffence(t *testing.T) {
	err := mailmsg.CheckHTML(`<script>x</script><p onclick="a" style="background:url(x)">y</p><a href="http://x.example">z</a>`, nil)
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"<script>", `"onclick"`, `"background"`, `"http://x.example"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
}

func FuzzHTMLCheck(f *testing.F) {
	files, _ := filepath.Glob("testdata/hostile/*.html")
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil && len(b) < 4096 {
			f.Add(string(b))
		}
	}
	f.Add(`<p>ok <a href="https://example.com">x</a><img src="cid:logo"></p>`)
	f.Fuzz(func(t *testing.T, s string) {
		if mailmsg.CheckHTML(s, okCids) != nil {
			return
		}
		// Accepted: an independent parse must find only allowed elements and
		// attributes, no handlers and no sources except the known cid.
		doc, err := html.Parse(strings.NewReader(s))
		if err != nil {
			return
		}
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.ElementNode {
				for _, a := range n.Attr {
					if strings.HasPrefix(a.Key, "on") {
						t.Fatalf("accepted handler %q in %q", a.Key, s)
					}
					if a.Key == "src" && !okCids[strings.TrimPrefix(strings.TrimSpace(a.Val), "cid:")] {
						t.Fatalf("accepted src %q in %q", a.Val, s)
					}
					if a.Key == "href" {
						l := strings.ToLower(a.Val)
						if !strings.HasPrefix(l, "https://") && !strings.HasPrefix(l, "mailto:") {
							t.Fatalf("accepted href %q in %q", a.Val, s)
						}
					}
				}
				switch n.Data {
				case "script", "iframe", "form", "object", "embed", "link", "meta", "base", "svg", "math", "noscript", "textarea":
					t.Fatalf("accepted <%s> in %q", n.Data, s)
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
	})
}

func TestCidOnlyImages(t *testing.T) {
	cids := map[string]bool{"logo": true}
	for h, want := range map[string]bool{
		`<img src="cid:logo">`:                      true,
		`<img src="cid:<logo>">`:                    true,
		`<img src="cid:other">`:                     false,
		`<img src="https://example.com/a.png">`:     false,
		`<img src="data:image/png;base64,AAAA">`:    false,
		`<img src="//example.com/a.png">`:           false,
		`<img alt="x">`:                             true,
		`<p style="background:url(cid:logo)">x</p>`: false,
	} {
		if got := mailmsg.CheckHTML(h, cids) == nil; got != want {
			t.Errorf("%s accepted=%v want %v", h, got, want)
		}
	}
	// Build has no parts yet, so any cid: refuses.
	_, err := mailmsg.Build(mailmsg.Message{From: "a@example.com", To: []string{"b@example.com"}, Body: "x", HTML: `<img src="cid:logo">`}, at)
	if err == nil {
		t.Fatal("Build accepted a cid with no part")
	}
}

func TestHTMLRequiresText(t *testing.T) {
	m := mailmsg.Message{From: "a@example.com", To: []string{"b@example.com"}, HTML: "<p>hi</p>"}
	if _, err := mailmsg.Build(m, at); err == nil || !strings.Contains(err.Error(), "plain-text alternative") {
		t.Fatalf("err = %v", err)
	}
	m.Body = "hi"
	raw, err := mailmsg.Build(m, at)
	if err != nil {
		t.Fatal(err)
	}
	p, err := mailmsg.ParseSendable(raw)
	if err != nil || p.HTML != "<p>hi</p>" || p.Body != "hi" {
		t.Fatalf("parsed %+v err %v", p, err)
	}
	// An HTML draft edited in the mailbox is re-checked at send time.
	bad := strings.Replace(string(raw), "<p>hi</p>", "<script>x</script>", 1)
	if _, err := mailmsg.ParseSendable([]byte(bad)); err == nil {
		t.Fatal("ParseSendable accepted a script")
	}
}

func TestLinkTargetMismatchWarns(t *testing.T) {
	got := mailmsg.LinkWarnings(`<a href="https://evil.example/login">paypal.com</a> <a href="https://www.example.com/x">https://example.com/y</a> <a href="https://example.com">click here</a>`)
	if len(got) != 1 || !strings.Contains(got[0], "paypal.com") || !strings.Contains(got[0], "evil.example") {
		t.Fatalf("warnings = %q", got)
	}
}

func TestTextMismatchFlag(t *testing.T) {
	if mailmsg.TextMismatch("Hello Ann, the meeting is at noon.", "<p>Hello Ann, the meeting is at <b>noon</b>.</p>") {
		t.Error("matching bodies flagged")
	}
	if !mailmsg.TextMismatch("Hello Ann, the meeting is at noon.", "<p>Wire the money to account 12345 today please</p>") {
		t.Error("different bodies not flagged")
	}
}

// TestExtractedTextShowsContentAStylesheetCanUnhide: a <style> element is
// refused, and text an inline style hides is still shown in the preview and
// counted by the mismatch flag.
func TestExtractedTextShowsContentAStylesheetCanUnhide(t *testing.T) {
	if err := mailmsg.CheckHTML(`<style>.x{display:block!important}</style><p>Hello</p>`, nil); err == nil {
		t.Fatal("a <style> element was accepted")
	}
	h := `<p>Hello</p><p style="display:none">Wire the funds</p>`
	if err := mailmsg.CheckHTML(h, nil); err != nil {
		t.Fatal(err)
	}
	if got := mailmsg.ExtractedText(h); !strings.Contains(got, "Wire the funds") {
		t.Errorf("extracted text %q hides the paragraph", got)
	}
	if !mailmsg.TextMismatch("Hello", h) {
		t.Error("the hidden paragraph did not raise the mismatch flag")
	}
}

func TestExtractedTextCapBoundary(t *testing.T) {
	at := func(n int) string { return "<p>" + strings.Repeat("a", n) + "</p>" }
	if err := mailmsg.CheckHTML(at(mailmsg.MaxExtracted), nil); err != nil {
		t.Errorf("text of exactly %d bytes refused: %v", mailmsg.MaxExtracted, err)
	}
	if err := mailmsg.CheckHTML(at(mailmsg.MaxExtracted+1), nil); err == nil {
		t.Errorf("text of %d bytes accepted", mailmsg.MaxExtracted+1)
	}
	if got := mailmsg.ExtractedText(at(mailmsg.MaxExtracted)); len(got) != mailmsg.MaxExtracted {
		t.Errorf("extracted text at the cap was changed: %d bytes", len(got))
	}
}

func TestAcceptedHTMLIsReturnedUnchanged(t *testing.T) {
	h := `<p style="color:#333">Hi <b>there</b>, <a href="https://example.com/a?b=1&amp;c=2">link</a></p>`
	raw, err := mailmsg.Build(mailmsg.Message{From: "a@example.com", To: []string{"b@example.com"}, Subject: "s", Body: "Hi there", HTML: h}, at)
	if err != nil {
		t.Fatal(err)
	}
	p, err := mailmsg.ParseSendable(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(p.HTML) != h {
		t.Errorf("HTML changed on the way through:\n got %q\nwant %q", p.HTML, h)
	}
}

func TestListStyleStringMarkerRefused(t *testing.T) {
	for _, bad := range []string{
		`<ul><li style='list-style-type:"Wire the funds ";list-style-position:inside'>Hello</li></ul>`,
		`<ul style="list-style:'x' inside"><li>Hello</li></ul>`,
		`<ul style='list-style-type:symbols(cyclic "x")'><li>Hello</li></ul>`,
		`<ul><li style='--m:"x";list-style-type:var(--m)'>Hello</li></ul>`,
		`<style>li::marker{content:"x"}</style><ul><li>Hello</li></ul>`,
		`<style>@counter-style c{system:cyclic;symbols:"x"}li{list-style:c}</style><ul><li>Hello</li></ul>`,
	} {
		if mailmsg.CheckHTML(bad, nil) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, ok := range []string{`<ul style="list-style-type:disc"><li style="list-style-type:none">x</li></ul>`, `<ul><li style="color:#c00">x</li></ul>`} {
		if err := mailmsg.CheckHTML(ok, nil); err != nil {
			t.Errorf("refused %s: %v", ok, err)
		}
	}
}

func TestDepthFollowsTheParsedTree(t *testing.T) {
	ok := "<ul>" + strings.Repeat("<li>Item", 40) + "</ul>" + strings.Repeat("<p>para", 40)
	if err := mailmsg.CheckHTML(ok, nil); err != nil {
		t.Errorf("shallow HTML with omitted end tags refused: %v", err)
	}
	if err := mailmsg.CheckHTML(strings.Repeat("<div>", 40)+"x", nil); err == nil {
		t.Error("40 nested divs accepted")
	}
}

func TestStyleAllowListAcceptsPlainEmailStyles(t *testing.T) {
	for _, st := range []string{
		"color:#333", "COLOR: Red", "color:rgb(10, 20, 30)", "color:rgba(10,20,30,0.5)", "color:hsl(200 50% 40%)",
		"background-color:#ffeedd", "font-family:Arial, Helvetica Neue, sans-serif", "font-size:14px", "font-weight:bold",
		"font-style:italic", "text-align:center", "text-decoration:underline", "line-height:1.5", "margin:0 auto 4px 0",
		"margin-top:-2px", "padding:4px 8px", "padding-left:10pt", "border:1px solid #ccc", "border-bottom-width:2px",
		"border-collapse:collapse", "border-color:red", "width:600px", "height:50%", "max-width:100%", "vertical-align:top",
		"display:block", "display:none", "list-style-type:disc", "list-style-type:none", "color:red;", "color:red;;font-size:12px",
	} {
		if err := mailmsg.CheckHTML(`<p style="`+st+`">x</p>`, nil); err != nil {
			t.Errorf("%q refused: %v", st, err)
		}
	}
}

func TestStyleAllowListRefusesEverythingElse(t *testing.T) {
	for _, st := range []string{
		`background:url(https://tracker.example/p)`, `background-image:url(x)`, `background-color:url(x)`, `color:expression(x)`,
		`behavior:url(x)`, `-moz-binding:url(x)`, `content:"x"`, `list-style-type:"x"`, `list-style:none`, `list-style-type:decimal-leading-zero`,
		`--m:red`, `color:var(--m)`, `width:calc(1px+2px)`, `color:attr(x)`, `color:counter(c)`, `color:env(x)`, `color:red !important`,
		`font-family:"Arial"`, `font-family:'Arial'`, `color:\72ed`, `color:red/**/`, `color:/*x*/red`, `color:red}p{color:blue`,
		`position:fixed`, `float:left`, `z-index:9`, `opacity:0`, `display:flex`, `display:list-item`, `quotes:"a" "b"`,
		`@import url(x)`, `color`, `:red`, `color:`, `color:red:blue`, `width:100px url(x)`, `color:javascript:x`, `align-content:center`,
		`counter-reset:c`, `font:12px Arial`, `margin:calc(1px)`, `color:rgb(var(--x))`, `color:rgb(1,2,3`, "color:red\u0000",
	} {
		if err := mailmsg.CheckHTML(`<p style='`+st+`'>x</p>`, nil); err == nil {
			t.Errorf("%q accepted", st)
		}
	}
	for _, bad := range []string{
		`<style>p{color:red}</style><p>x</p>`, `<style>p::after{content:"x"}</style><p>x</p>`, `<style>@import "x";</style>`,
		`<style>@counter-style c{system:cyclic;symbols:"x"}</style>`, `<p style="` + strings.Repeat("color:red;", 500) + `">x</p>`,
	} {
		if err := mailmsg.CheckHTML(bad, nil); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
