package smtpimap

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/change-fabric/moose/internal/email/provider"
)

// ---- HTML-only bodies ----

// A search hit carries a snippet, from the text part or, for an HTML-only
// message, from the HTML, but no body.
func TestSearchHitsHaveSnippets(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	seedPlain(f, "INBOX", "plain hit", time.Now().Add(-time.Hour))
	html := "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: html hit\r\nMessage-ID: <hit@qa.test>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n<html><body><p>Hello from <b>html</b></p></body></html>\r\n"
	f.appendRaw("INBOX", []byte(html), nil, time.Now())
	res, err := p.Search(ctx, provider.Query{Subject: "hit"})
	if err != nil || len(res.Messages) != 2 {
		t.Fatalf("search = %+v, %v", res, err)
	}
	want := map[string]string{"html hit": "Hello from html", "plain hit": "body of plain hit"}
	for _, m := range res.Messages {
		if m.Snippet != want[m.Subject] {
			t.Errorf("%s snippet = %q, want %q", m.Subject, m.Snippet, want[m.Subject])
		}
		if m.BodyText != "" || m.BodyHTML != "" {
			t.Errorf("%s: a search hit carries a body", m.Subject)
		}
	}
}

// A search reads the whole header apart from the text prefix, so a hit whose
// headers run past the snippet read still has its sender, subject and snippet.
func TestSearchHitWithHeadersLongerThanTheSnippetRead(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	var pad strings.Builder
	for i := 0; pad.Len() < 2*snippetFetchCap; i++ {
		fmt.Fprintf(&pad, "Received: from relay%d.qa.test by mx.qa.test; Fri, 18 Dec 2026 10:00:00 +0000\r\n", i)
	}
	raw := pad.String() + "From: big@qa.test\r\nTo: " + testUser + "\r\nSubject: long headers\r\nMessage-ID: <big@qa.test>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nbody after long headers\r\n"
	f.appendRaw("INBOX", []byte(raw), nil, time.Now())
	res, err := p.Search(ctx, provider.Query{Subject: "long headers"})
	if err != nil || len(res.Messages) != 1 {
		t.Fatalf("search = %+v, %v", res, err)
	}
	m := res.Messages[0]
	if m.Subject != "long headers" || m.From.Email != "big@qa.test" || m.Snippet != "body after long headers" {
		t.Errorf("hit = subject %q from %q snippet %q, want the headers and body past %d bytes", m.Subject, m.From.Email, m.Snippet, snippetFetchCap)
	}
}

func TestHTMLOnlyMessageHasTextBody(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	raw := "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: html only\r\nMessage-ID: <html@qa.test>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"<html><head><style>p{color:red}</style></head><body><p>Hello <b>there</b>,</p><p>Your invoice=\r\n is ready.</p></body></html>\r\n"
	id, _ := f.appendRaw("INBOX", []byte(raw), nil, time.Now())
	m, err := p.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.BodyText != "Hello there,\n\nYour invoice is ready." {
		t.Errorf("BodyText = %q", m.BodyText)
	}
	if !strings.Contains(m.BodyHTML, "<b>there</b>") || m.Snippet != "Hello there, Your invoice is ready." {
		t.Errorf("html %q snippet %q", m.BodyHTML, m.Snippet)
	}
	th, err := p.GetThread(ctx, m.ThreadID)
	if err != nil || len(th.Messages) != 1 || th.Messages[0].BodyText != m.BodyText || th.Messages[0].Snippet == "" {
		t.Fatalf("thread = %+v, %v", th, err)
	}
}

func TestHTMLToTextDropsScriptAndStyle(t *testing.T) {
	in := `<html><head><title>T</title><style>.x{display:none}</style><script>var a = "<p>no</p>";</script></head>` +
		`<body><script type="text/javascript">alert(1)</script><div>kept</div><style>b{}</style><p>also kept</p></body></html>`
	if got := htmlToText(in); got != "kept\n\nalso kept" {
		t.Fatalf("htmlToText = %q", got)
	}
}

func TestHTMLToTextDecodesEntitiesAndLineBreaks(t *testing.T) {
	in := "<p>Tom &amp; Jerry&nbsp;&lt;3 &#233;t&eacute; caf&eacute;</p>line one<br>line two<br/>  spaced\n\t out  <ul><li>a</li><li>b</li></ul>"
	want := "Tom & Jerry <3 été café\n\nline one\nline two\nspaced out\n\n- a\n- b"
	if got := htmlToText(in); got != want {
		t.Fatalf("htmlToText = %q, want %q", got, want)
	}
}

func TestTextPlainPreferredWhenPresent(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	raw := "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: both\r\nMessage-ID: <both@qa.test>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=alt\r\n\r\n" +
		"--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>from html</p>\r\n" +
		"--alt\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nfrom plain\r\n--alt--\r\n"
	id, _ := f.appendRaw("INBOX", []byte(raw), nil, time.Now())
	m, err := p.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(m.BodyText) != "from plain" || !strings.Contains(m.BodyHTML, "from html") {
		t.Fatalf("text %q html %q", m.BodyText, m.BodyHTML)
	}
}

// ---- body structure fallback ----

// pngBytes stands in for a small image attachment.
var pngBytes = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")

// mixedAltPNG is the Bridge shape: multipart/mixed holding a
// multipart/alternative (text and HTML) and a base64 image/png attachment.
func mixedAltPNG(subject string) []byte {
	enc := base64.StdEncoding.EncodeToString(pngBytes)
	return []byte("From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: " + subject + "\r\nMessage-ID: <" + subject + "@qa.test>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=mix\r\n\r\n" +
		"--mix\r\nContent-Type: multipart/alternative; boundary=alt\r\n\r\n" +
		"--alt\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nHello plain\r\n" +
		"--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Hello <b>html</b></p>\r\n--alt--\r\n" +
		"--mix\r\nContent-Type: image/png; name=\"pixel.png\"\r\nContent-Disposition: attachment; filename=\"pixel.png\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		enc + "\r\n--mix--\r\n")
}

// bridgeStructure is what the proxy puts in place of the server's body
// structure: the nested multipart has a NIL where the library expects either
// another "(" child or the quoted subtype, as Proton Bridge 3.27.2 sends.
const bridgeStructure = `(` +
	`(("text" "plain" ("charset" "utf-8") NIL NIL "7bit" 13 1)("text" "html" ("charset" "utf-8") NIL NIL "7bit" 26 1) NIL ("boundary" "alt") NIL NIL NIL)` +
	`("image" "png" ("name" "pixel.png") NIL NIL "base64" 52 NIL ("attachment" ("filename" "pixel.png")) NIL NIL)` +
	` "mixed" ("boundary" "mix") NIL NIL NIL)`

// bridgeProxy is a TLS front for a cleartext fixture that rewrites every body
// structure in a FETCH response to bridgeStructure and records the commands
// the client sends.
type bridgeProxy struct {
	port    int
	rewrite atomic.Bool
	// onlyUID limits the rewrite to the FETCH line of one UID (0: all).
	onlyUID atomic.Uint32
	// lieSize reports every RFC822.SIZE as 10 bytes.
	lieSize atomic.Bool
	mu      sync.Mutex
	cmds    strings.Builder
}

func (bp *bridgeProxy) commands() string {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	return bp.cmds.String()
}

func (bp *bridgeProxy) Write(b []byte) (int, error) {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	return bp.cmds.Write(b)
}

func newBridgeProxy(t *testing.T, f *fixture) *bridgeProxy {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{f.ca.leaf(t, "localhost")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	bp := &bridgeProxy{port: ln.Addr().(*net.TCPAddr).Port}
	bp.rewrite.Store(true)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go bp.serve(c, f.imapPort)
		}
	}()
	return bp
}

func (bp *bridgeProxy) serve(c net.Conn, backend int) {
	defer c.Close()
	b, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(backend)))
	if err != nil {
		return
	}
	defer b.Close()
	go func() { _, _ = io.Copy(io.MultiWriter(b, bp), c) }()
	r := bufio.NewReader(b)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			if strings.HasPrefix(line, "* ") && strings.Contains(line, " FETCH (") {
				uid := bp.onlyUID.Load()
				if bp.rewrite.Load() && (uid == 0 || strings.Contains(line, "UID "+strconv.Itoa(int(uid))+" ")) {
					line = replaceStructure(line)
				}
				if bp.lieSize.Load() {
					line = sizeRe.ReplaceAllString(line, "RFC822.SIZE 10")
				}
			}
			if _, werr := io.WriteString(c, line); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

var sizeRe = regexp.MustCompile(`RFC822\.SIZE \d+`)

// replaceStructure swaps the parenthesised BODY or BODYSTRUCTURE value in a
// FETCH line for bridgeStructure.
func replaceStructure(line string) string {
	for _, kw := range []string{"BODYSTRUCTURE (", "BODY ("} {
		i := strings.Index(line, kw)
		if i < 0 {
			continue
		}
		start := i + len(kw) - 1
		depth, quoted := 0, false
		for j := start; j < len(line); j++ {
			switch c := line[j]; {
			case quoted && c == '\\':
				j++
			case c == '"':
				quoted = !quoted
			case !quoted && c == '(':
				depth++
			case !quoted && c == ')':
				depth--
				if depth == 0 {
					return line[:start] + bridgeStructure + line[j+1:]
				}
			}
		}
	}
	return line
}

// bridgeFixture is a cleartext fixture behind a bridgeProxy, holding one
// mixedAltPNG message (unread) in INBOX. It returns a provider dialing the
// proxy and the message id.
func bridgeFixture(t *testing.T) (*fixture, *bridgeProxy, *Provider, string) {
	t.Helper()
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	bp := newBridgeProxy(t, f)
	id := appendPlain(t, f, mixedAltPNG("bridge"))
	cfg := f.config()
	cfg.IMAPPort = bp.port
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return f, bp, p, id
}

// appendPlain stores raw in INBOX of a cleartext fixture, unread, and returns
// its message id.
func appendPlain(t *testing.T, f *fixture, raw []byte) string {
	t.Helper()
	return appendPlainIn(t, f, "INBOX", raw)
}

// appendPlainIn is appendPlain for any mailbox.
func appendPlainIn(t *testing.T, f *fixture, box string, raw []byte) string {
	t.Helper()
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.imapPort)))
	if err != nil {
		t.Fatal(err)
	}
	c := imapclient.New(conn, nil)
	defer c.Close()
	if err := c.Login(testUser, testPass).Wait(); err != nil {
		t.Fatal(err)
	}
	cmd := c.Append(box, int64(len(raw)), &imap.AppendOptions{Time: time.Now()})
	if _, err := cmd.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := cmd.Wait()
	if err != nil {
		t.Fatal(err)
	}
	return messageID(box, data.UIDValidity, data.UID)
}

// proxyFetchErr fetches the body structure through the proxy with a plain
// client and returns the error the imap library reports.
func proxyFetchErr(t *testing.T, f *fixture, bp *bridgeProxy, extended bool) error {
	t.Helper()
	conn, err := tls.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(bp.port)), &tls.Config{RootCAs: f.ca.pool, ServerName: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	c := imapclient.New(conn, nil)
	defer c.Close()
	if err := c.Login(testUser, testPass).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Select("INBOX", &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		t.Fatal(err)
	}
	_, err = c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodyStructure: &imap.FetchItemBodyStructure{Extended: extended}}).Collect()
	return err
}

func TestBodyStructureNILInNestedMultipartFallsBack(t *testing.T) {
	f, bp, p, id := bridgeFixture(t)
	// The fake reproduces the production failure for both structure forms.
	for _, ext := range []bool{true, false} {
		err := proxyFetchErr(t, f, bp, ext)
		if err == nil || !strings.Contains(err.Error(), `in body-type-mpart: in body-type-mpart: imapwire: expected '(', got "N"`) || !isStructureErr(err) {
			t.Fatalf("extended=%v: fake fetch err = %v, want the Bridge parse error", ext, err)
		}
	}
	m, err := p.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !m.HasAttachments || len(m.Attachments) != 1 {
		t.Fatalf("attachments = %+v", m.Attachments)
	}
	a := m.Attachments[0]
	if a.ID != "2" || a.Filename != "pixel.png" || a.MIMEType != "image/png" || a.Size != int64(len(pngBytes)) {
		t.Errorf("attachment = %+v", a)
	}
	if strings.TrimSpace(m.BodyText) != "Hello plain" || !strings.Contains(m.BodyHTML, "<b>html</b>") || m.Subject != "bridge" {
		t.Errorf("message = %+v", m)
	}
	res, err := p.Search(ctx, provider.Query{})
	if err != nil || len(res.Messages) != 1 || !res.Messages[0].HasAttachments || res.Messages[0].ID != id {
		t.Fatalf("search = %+v, %v", res, err)
	}
	th, err := p.GetThread(ctx, m.ThreadID)
	if err != nil || len(th.Messages) != 1 || len(th.Messages[0].Attachments) != 1 {
		t.Fatalf("thread = %+v, %v", th, err)
	}
}

func TestOpenAttachmentViaRawFallbackMatchesPartPaths(t *testing.T) {
	_, bp, p, id := bridgeFixture(t)
	// Without the rewrite the server's own structure names the parts.
	bp.rewrite.Store(false)
	direct, err := p.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	bp.rewrite.Store(true)
	fallback, err := p.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(direct.Attachments) != 1 || len(fallback.Attachments) != 1 || direct.Attachments[0] != fallback.Attachments[0] {
		t.Fatalf("listing differs: direct %+v, fallback %+v", direct.Attachments, fallback.Attachments)
	}
	for _, rewrite := range []bool{true, false} {
		bp.rewrite.Store(rewrite)
		rc, meta, err := p.OpenAttachment(ctx, id, fallback.Attachments[0].ID)
		if err != nil {
			t.Fatalf("rewrite=%v: %v", rewrite, err)
		}
		got, _ := io.ReadAll(rc)
		rc.Close()
		if string(got) != string(pngBytes) || meta.Filename != "pixel.png" || meta.MIMEType != "image/png" {
			t.Errorf("rewrite=%v: got %d bytes, meta %+v", rewrite, len(got), meta)
		}
	}
	bp.rewrite.Store(true)
	for _, bad := range []string{"1", "1.1", "1.2", "3", "2.1"} {
		if _, _, err := p.OpenAttachment(ctx, id, bad); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("OpenAttachment(%q) err = %v, want ErrNotFound", bad, err)
		}
	}
	if got := partPaths(t, mixedAltPNG("x")); got != "1.1 1.2 2" {
		t.Errorf("raw part paths = %q", got)
	}
}

func partPaths(t *testing.T, raw []byte) string {
	t.Helper()
	parts, err := rawParts(raw)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range parts {
		ids = append(ids, partPath(p.path))
	}
	return strings.Join(ids, " ")
}

func TestFallbackUsesPeekNotSetsSeen(t *testing.T) {
	_, bp, p, id := bridgeFixture(t)
	for i := 0; i < 2; i++ {
		m, err := p.GetMessage(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !m.Unread {
			t.Fatalf("read %d: message marked seen", i)
		}
	}
	rc, _, err := p.OpenAttachment(ctx, id, "2")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	cmds := bp.commands()
	if !strings.Contains(cmds, "BODY.PEEK[]") {
		t.Fatalf("no BODY.PEEK[] in commands:\n%s", cmds)
	}
	for _, line := range strings.Split(cmds, "\n") {
		if strings.Contains(line, "FETCH") && strings.Contains(strings.ReplaceAll(line, "BODY.PEEK[", ""), "BODY[") {
			t.Errorf("non-peek body fetch: %q", line)
		}
	}
	bp.rewrite.Store(false)
	if m, err := p.GetMessage(ctx, id); err != nil || !m.Unread {
		t.Fatalf("after fallback reads: unread=%v err=%v", m.Unread, err)
	}
}

func TestFallbackSizeCapReturnsError(t *testing.T) {
	_, _, p, id := bridgeFixture(t)
	old := rawFallbackCap
	rawFallbackCap = 100
	t.Cleanup(func() { rawFallbackCap = old })
	if _, err := p.GetMessage(ctx, id); !errors.Is(err, provider.ErrTooLarge) || !strings.Contains(err.Error(), "over the 100 byte limit") {
		t.Errorf("GetMessage err = %v, want ErrTooLarge naming the limit", err)
	}
	if _, _, err := p.OpenAttachment(ctx, id, "2"); !errors.Is(err, provider.ErrTooLarge) {
		t.Errorf("OpenAttachment err = %v, want ErrTooLarge", err)
	}
}

func TestBasicBodyStructureKeepsDispositionAndFilename(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	// notes.txt is a text/plain part whose filename is only in
	// Content-Disposition, which the basic BODY structure leaves out.
	raw := "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: disp\r\nMessage-ID: <disp@qa.test>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
		"--m\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Disposition: attachment; filename=\"notes.txt\"\r\n\r\nnote text\r\n" +
		"--m\r\nContent-Type: text/plain\r\nContent-Disposition: attachment\r\n\r\nunnamed\r\n--m--\r\n"
	id, _ := f.appendRaw("INBOX", []byte(raw), nil, time.Now())
	m, err := p.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Attachments) != 2 || m.Attachments[0].ID != "2" || m.Attachments[0].Filename != "notes.txt" || m.Attachments[1].ID != "3" {
		t.Fatalf("attachments = %+v", m.Attachments)
	}
	if strings.TrimSpace(m.BodyText) != "body" {
		t.Errorf("body = %q", m.BodyText)
	}
	for att, want := range map[string]string{"2": "note text", "3": "unnamed"} {
		rc, meta, err := p.OpenAttachment(ctx, id, att)
		if err != nil {
			t.Fatalf("OpenAttachment(%s): %v", att, err)
		}
		got, _ := io.ReadAll(rc)
		rc.Close()
		if string(got) != want || (att == "2" && meta.Filename != "notes.txt") {
			t.Errorf("OpenAttachment(%s) = %q %+v", att, got, meta)
		}
	}
	if _, _, err := p.OpenAttachment(ctx, id, "1"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("body part as attachment err = %v", err)
	}
	if strings.Contains(f.imapWire.String(), "BODYSTRUCTURE") {
		t.Error("provider asked for the extended BODYSTRUCTURE")
	}
}

func TestFallbackBoundsReadWhenServerMisreportsSize(t *testing.T) {
	_, bp, p, id := bridgeFixture(t)
	old := rawFallbackCap
	rawFallbackCap = 100
	t.Cleanup(func() { rawFallbackCap = old })
	bp.lieSize.Store(true) // RFC822.SIZE says 10; the message is far over 100
	if _, err := p.GetMessage(ctx, id); !errors.Is(err, provider.ErrTooLarge) || !strings.Contains(err.Error(), "over the 100 byte limit") {
		t.Fatalf("GetMessage err = %v, want ErrTooLarge", err)
	}
	if _, _, err := p.OpenAttachment(ctx, id, "2"); !errors.Is(err, provider.ErrTooLarge) {
		t.Errorf("OpenAttachment err = %v, want ErrTooLarge", err)
	}
	if !strings.Contains(bp.commands(), "BODY.PEEK[]<0.101>") {
		t.Errorf("whole-message read not bounded to cap+1:\n%s", bp.commands())
	}
}

func TestSearchSkipsOversizedFallbackAndLogsCount(t *testing.T) {
	f, _, p, small := bridgeFixture(t)
	appendPlain(t, f, append(mixedAltPNG("big"), []byte(strings.Repeat("x", 400))...))
	old := rawFallbackCap
	rawFallbackCap = int64(len(mixedAltPNG("bridge")) + 50)
	t.Cleanup(func() { rawFallbackCap = old })
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	res, err := p.Search(ctx, provider.Query{})
	if err != nil || len(res.Messages) != 1 || res.Messages[0].ID != small {
		t.Fatalf("search = %+v, %v", res, err)
	}
	if got := logs.String(); !strings.Contains(got, "1 of 2 messages skipped") || strings.Contains(got, "big") {
		t.Errorf("log = %q, want a count and no content", got)
	}
}

func TestSearchFallsBackOnlyForTheBrokenMessage(t *testing.T) {
	f, bp, p, broken := bridgeFixture(t)
	clean := appendPlain(t, f, mixedAltPNG("clean"))
	_, _, uid, err := parseMessageID(broken)
	if err != nil {
		t.Fatal(err)
	}
	bp.onlyUID.Store(uint32(uid))
	res, err := p.Search(ctx, provider.Query{})
	if err != nil || len(res.Messages) != 2 || res.Messages[0].ID != clean || res.Messages[1].ID != broken || !res.Messages[1].HasAttachments {
		t.Fatalf("search = %+v, %v", res, err)
	}
	// A whole-message read asks for the body alone; a search's snippet read
	// asks for flags and structure with it.
	if n := strings.Count(bp.commands(), "(UID BODY.PEEK[]<0."); n != 1 {
		t.Errorf("whole-message reads = %d, want 1 (the broken message only):\n%s", n, bp.commands())
	}
}

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &logs
}

func TestSearchLimitOneSkipsOversizedFallback(t *testing.T) {
	_, _, p, id := bridgeFixture(t)
	old := rawFallbackCap
	rawFallbackCap = 100
	t.Cleanup(func() { rawFallbackCap = old })
	logs := captureLog(t)
	for _, q := range []provider.Query{{Limit: 1}, {}} {
		res, err := p.Search(ctx, q)
		if err != nil || len(res.Messages) != 0 {
			t.Fatalf("search %+v = %+v, %v; want no error and the oversized message skipped", q, res, err)
		}
	}
	if !strings.Contains(logs.String(), "1 of 1 messages skipped") {
		t.Errorf("log = %q", logs.String())
	}
	// A single-message read still reports the limit.
	if _, err := p.GetMessage(ctx, id); !errors.Is(err, provider.ErrTooLarge) {
		t.Errorf("GetMessage err = %v, want ErrTooLarge", err)
	}
}

func TestGetThreadSkipsSingleOversizedMessageFromOneMailbox(t *testing.T) {
	f, _, p, _ := bridgeFixture(t) // INBOX: <bridge@qa.test>, broken structure, over the cap below
	reply := []byte("From: " + testUser + "\r\nTo: a@qa.test\r\nSubject: Re: bridge\r\nMessage-ID: <reply@qa.test>\r\n" +
		"References: <bridge@qa.test>\r\nIn-Reply-To: <bridge@qa.test>\r\n\r\nthanks\r\n")
	sent := appendPlainIn(t, f, "Sent", reply)
	old := rawFallbackCap
	rawFallbackCap = int64(len(reply) + 50)
	t.Cleanup(func() { rawFallbackCap = old })
	logs := captureLog(t)
	th, err := p.GetThread(ctx, b64.EncodeToString([]byte("<bridge@qa.test>")))
	if err != nil || len(th.Messages) != 1 || th.Messages[0].ID != sent || strings.TrimSpace(th.Messages[0].BodyText) != "thanks" {
		t.Fatalf("thread = %+v, %v; want the Sent reply only", th, err)
	}
	if !strings.Contains(logs.String(), "1 of 1 messages skipped") {
		t.Errorf("log = %q", logs.String())
	}
}

// dispositionOnly is a multipart/mixed message whose one attachment is a
// text/plain part named only in Content-Disposition.
const dispositionOnly = "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: disp only\r\nMessage-ID: <disponly@qa.test>\r\nMIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=m\r\n\r\n" +
	"--m\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
	"--m\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=\"notes.txt\"\r\n\r\nnote\r\n--m--\r\n"

func TestSearchSeesDispositionOnlyAttachment(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	id, _ := f.appendRaw("INBOX", []byte(dispositionOnly), nil, time.Now())
	seedPlain(f, "INBOX", "plain one", time.Now())
	res, err := p.Search(ctx, provider.Query{HasAttachment: true})
	if err != nil || len(res.Messages) != 1 || res.Messages[0].ID != id || !res.Messages[0].HasAttachments {
		t.Fatalf("has-attachment search = %+v, %v", res, err)
	}
}

func TestTruncatedReadKeepsCutPartHeaders(t *testing.T) {
	big := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("z", threadFetchCap)))
	raw := "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: cut\r\nMessage-ID: <cut@qa.test>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
		"--m\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"big.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + big + "\r\n" +
		"--m\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=\"notes.txt\"\r\n\r\nnote\r\n--m--\r\n"
	// rawParts keeps the header of the part the cut falls in.
	parts, err := rawParts([]byte(raw[:len(raw)/2]))
	if err == nil || len(parts) != 2 || parts[1].filename != "big.bin" || parts[1].disposition != "attachment" {
		t.Fatalf("truncated rawParts = %+v, %v", parts, err)
	}
	// GetThread reads 256 KiB: the cut is inside big.bin, and notes.txt
	// comes after it.
	f := newFixture(t)
	p := f.provider()
	f.appendRaw("INBOX", []byte(raw), nil, time.Now())
	th, err := p.GetThread(ctx, b64.EncodeToString([]byte("<cut@qa.test>")))
	if err != nil || len(th.Messages) != 1 {
		t.Fatalf("thread = %+v, %v", th, err)
	}
	atts := th.Messages[0].Attachments
	if len(atts) != 2 || atts[0].ID != "2" || atts[0].Filename != "big.bin" || atts[1].ID != "3" || atts[1].Filename != "notes.txt" {
		t.Errorf("attachments = %+v", atts)
	}
}
