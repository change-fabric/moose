package smtpimap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/provider"
)

// bridgeCostProxy is a TLS front for a cleartext fixture that charges what
// Proton Bridge's IMAP server does. Its SEARCH loads data for every message in
// the mailbox whatever UID range is asked: the date from the database for
// SINCE and BEFORE, the whole message for a header or text key. Its FETCH
// loads only the messages named.
type bridgeCostProxy struct {
	port        int
	searchDate  time.Duration // a SEARCH on dates
	searchWhole time.Duration // a SEARCH that reads messages
	perEnvelope time.Duration // each message of an envelope FETCH
	perBody     time.Duration // each message of a body FETCH

	mu         sync.Mutex
	searches   []string
	fetched    []int // UIDs asked for by envelope FETCHes
	calls      int
	incomplete int // messages the last follow was told were not read in full
}

var uidFetchRe = regexp.MustCompile(`UID FETCH ([0-9:,]+) `)

func newBridgeCostProxy(t *testing.T, f *fixture) *bridgeCostProxy {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{f.ca.leaf(t, "localhost")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	bp := &bridgeCostProxy{port: ln.Addr().(*net.TCPAddr).Port}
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

func (bp *bridgeCostProxy) cost(line string) time.Duration {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	if strings.Contains(line, " UID SEARCH ") {
		bp.searches = append(bp.searches, strings.TrimSpace(line))
		for _, k := range []string{" TEXT ", " BODY ", " HEADER ", " FROM ", " TO ", " SUBJECT "} {
			if strings.Contains(line, k) {
				return bp.searchWhole
			}
		}
		if strings.Contains(line, "SINCE ") || strings.Contains(line, "BEFORE ") {
			return bp.searchDate
		}
		return 0
	}
	m := uidFetchRe.FindStringSubmatch(line)
	if m == nil {
		return 0
	}
	n := 0
	env := strings.Contains(line, "ENVELOPE")
	for _, r := range strings.Split(m[1], ",") {
		a, b, ranged := strings.Cut(r, ":")
		lo, _ := strconv.Atoi(a)
		hi := lo
		if ranged {
			hi, _ = strconv.Atoi(b)
		}
		n += hi - lo + 1
		for u := lo; env && u <= hi; u++ {
			bp.fetched = append(bp.fetched, u)
		}
	}
	// Any body section, even one header field, makes Bridge load the message.
	if !strings.Contains(line, "BODY.PEEK[") {
		return time.Duration(n) * bp.perEnvelope
	}
	return time.Duration(n) * bp.perBody
}

func (bp *bridgeCostProxy) serve(c net.Conn, backend int) {
	defer c.Close()
	b, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(backend)))
	if err != nil {
		return
	}
	defer b.Close()
	go func() { _, _ = io.Copy(c, b) }()
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		time.Sleep(bp.cost(line))
		if _, werr := io.WriteString(b, line); werr != nil || err != nil {
			return
		}
	}
}

func (bp *bridgeCostProxy) provider(t *testing.T, f *fixture) *Provider {
	t.Helper()
	cfg := f.config()
	cfg.IMAPPort, cfg.MatchLocally = bp.port, true
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// file adds a message received at at straight to the fixture's store.
func (f *fixture) file(t *testing.T, box, raw string, at time.Time) {
	t.Helper()
	if _, err := f.user.Append(box, literal{bytes.NewReader([]byte(raw))}, &imap.AppendOptions{Time: at}); err != nil {
		t.Fatal(err)
	}
}

type literal struct{ *bytes.Reader }

func (l literal) Size() int64 { return l.Reader.Size() }

func note(from, subject, body string) string {
	return "From: " + from + "\r\nTo: " + testUser + "\r\nSubject: " + subject + "\r\n\r\n" + body + "\r\n"
}

// follow runs q and its cursors to the end, each call under budget. It fails
// if a call is partial with no cursor, or a hit repeats.
func (bp *bridgeCostProxy) follow(t *testing.T, p *Provider, q provider.Query, budget time.Duration, maxCalls int) []string {
	t.Helper()
	var got []string
	seen := map[string]bool{}
	bp.incomplete = 0
	for bp.calls = 1; ; bp.calls++ {
		cctx, cancel := context.WithTimeout(ctx, budget)
		res, err := p.Search(cctx, q)
		cancel()
		if err != nil {
			t.Fatalf("call %d: %v", bp.calls, err)
		}
		bp.incomplete += res.Incomplete
		for _, m := range res.Messages {
			if seen[m.ID] {
				t.Fatalf("%q returned twice", m.Subject)
			}
			seen[m.ID] = true
			got = append(got, m.Subject)
		}
		if q.Cursor = res.NextCursor; q.Cursor == "" {
			if res.Partial {
				t.Fatalf("call %d ended partial with no cursor; got %v", bp.calls, got)
			}
			return got
		}
		if bp.calls == maxCalls {
			t.Fatalf("not finished after %d calls; cursor %q, got %v", maxCalls, q.Cursor, got)
		}
	}
}

func shrinkReserve(t *testing.T) {
	old := searchReserve
	searchReserve = 100 * time.Millisecond
	t.Cleanup(func() { searchReserve = old })
}

// A text search on Bridge follows its cursors to the end, although one server
// SEARCH for text would outlast every call. It reads text the way a person
// does: decoded, and across a line break.
func TestBridgeTextSearchFollowsCursorsToTheEnd(t *testing.T) {
	shrinkReserve(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 300; i++ {
		raw := note("n@qa.test", fmt.Sprintf("note %d", i), "nothing here")
		switch i {
		case 5:
			raw = note("n@qa.test", "wrapped", "your background\r\ncheck is done")
		case 150:
			raw = "From: n@qa.test\r\nSubject: encoded\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
				base64.StdEncoding.EncodeToString([]byte("<p>Your <b>Background</b> check</p>")) + "\r\n"
		case 290:
			raw = note("n@qa.test", "Background check started", "see portal")
		}
		f.file(t, "INBOX", raw, at)
	}
	f.file(t, "Sent", note(testUser, "sent one", "about the background check"), at)
	bp := newBridgeCostProxy(t, f)
	bp.searchWhole, bp.perBody = 5*time.Second, 5*time.Millisecond // all bodies: 1.5s
	got := bp.follow(t, bp.provider(t, f), provider.Query{Text: "background check", Limit: 5}, 900*time.Millisecond, 12)
	if len(got) != 4 {
		t.Fatalf("got %v; want the four messages with the phrase", got)
	}
	for _, want := range []string{"Background check started", "encoded", "wrapped", "sent one"} {
		if !strings.Contains(strings.Join(got, "|"), want) {
			t.Errorf("%q missing from %v", want, got)
		}
	}
}

// after bounds a header search before any envelope is read, so it ends
// without walking years of older mail.
func TestBridgeAfterBoundsTheUIDsRead(t *testing.T) {
	shrinkReserve(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 2000; i++ {
		day := at.AddDate(-1, 0, 0)
		if i > 1900 {
			day = at
		}
		who := "noise@qa.test"
		if i%950 == 1 { // 1, 951, 1901
			who = "Pat Payer <pat@payer.test>"
		}
		f.file(t, "INBOX", note(who, fmt.Sprintf("note %d", i), "x"), day)
	}
	bp := newBridgeCostProxy(t, f)
	bp.searchWhole, bp.searchDate, bp.perEnvelope = 5*time.Second, 200*time.Millisecond, time.Millisecond
	q := provider.Query{From: "payer", Mailbox: "INBOX", After: at.AddDate(0, 0, -60), Limit: 5}
	if got := bp.follow(t, bp.provider(t, f), q, 1500*time.Millisecond, 1); fmt.Sprint(got) != "[note 1901]" {
		t.Fatalf("got %v", got)
	}
	for _, u := range bp.fetched {
		if u <= 1900 {
			t.Fatalf("read the envelope of UID %d, older than after", u)
		}
	}
}

// A search on dates alone is one SEARCH: its cost does not depend on the UID
// range, so a second step would only pay it again.
func TestBridgeDateSearchIsOneSearchPerPage(t *testing.T) {
	shrinkReserve(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 1500; i++ {
		f.file(t, "INBOX", note("n@qa.test", fmt.Sprintf("note %d", i), "x"), at.AddDate(0, 0, i/100))
	}
	bp := newBridgeCostProxy(t, f)
	bp.searchDate = 400 * time.Millisecond
	q := provider.Query{Mailbox: "INBOX", Before: at.AddDate(0, 0, 1), Limit: 25}
	if got := bp.follow(t, bp.provider(t, f), q, 1500*time.Millisecond, 4); len(got) != 99 {
		t.Fatalf("got %d messages, want the 99 of the first day", len(got))
	}
	if len(bp.searches) != bp.calls {
		t.Fatalf("sent %d searches over %d pages: %v", len(bp.searches), bp.calls, bp.searches)
	}
}

// When even the date SEARCH is too slow, the search still gets through on
// envelopes, whose dates it checks itself.
func TestBridgeSlowDateSearchFallsBackToEnvelopes(t *testing.T) {
	shrinkReserve(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 100; i++ {
		f.file(t, "INBOX", note("n@qa.test", fmt.Sprintf("note %d", i), "x"), at.AddDate(0, 0, i))
	}
	bp := newBridgeCostProxy(t, f)
	bp.searchDate = 5 * time.Second
	q := provider.Query{Mailbox: "INBOX", After: at.AddDate(0, 0, 99), Limit: 5}
	if got := bp.follow(t, bp.provider(t, f), q, 1200*time.Millisecond, 2); fmt.Sprint(got) != "[note 100 note 99]" {
		t.Fatalf("got %v", got)
	}
}

// A step that took a while is followed by a smaller one that fits, not by
// giving up with most of the time unused.
func TestSearchUsesTheTimeItHas(t *testing.T) {
	shrinkReserve(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 3000; i++ {
		f.file(t, "INBOX", note("n@qa.test", fmt.Sprintf("note %d", i), "x"), at)
	}
	bp := newBridgeCostProxy(t, f)
	bp.perEnvelope = time.Millisecond // the first 500: 0.5s
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, err := bp.provider(t, f).Search(cctx, provider.Query{Mailbox: "INBOX", Subject: "absent"})
	if err != nil || !res.Partial || res.NextCursor == "" {
		t.Fatalf("partial=%v cursor=%q err=%v", res.Partial, res.NextCursor, err)
	}
	if len(bp.fetched) < 1000 {
		t.Fatalf("read %d envelopes in a 2s call that reads 1000 a second", len(bp.fetched))
	}
}

// Text past the first read of a long message is still searched, and an
// attachment search asks only for the header that decides it.
func TestBridgeLongTextAndAttachmentSearch(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f.file(t, "INBOX", note("n@qa.test", "long", strings.Repeat("filler line\r\n", 8000)+"needle"), at)
	f.file(t, "INBOX", "From: n@qa.test\r\nSubject: with file\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nhi\r\n--b\r\n"+
		"Content-Type: application/pdf; name=\"needle.pdf\"\r\nContent-Disposition: attachment; filename=\"needle.pdf\"\r\n\r\npdf\r\n--b--\r\n", at)
	bp := newBridgeCostProxy(t, f)
	bp.searchWhole = 5 * time.Second
	p := bp.provider(t, f)
	if got := bp.follow(t, p, provider.Query{Text: "NEEDLE", Mailbox: "INBOX"}, 3*time.Second, 1); fmt.Sprint(got) != "[with file long]" {
		t.Errorf("text: %v", got)
	}
	if got := bp.follow(t, p, provider.Query{HasAttachment: true, Mailbox: "INBOX"}, 3*time.Second, 1); fmt.Sprint(got) != "[with file]" {
		t.Errorf("attachment: %v", got)
	}
}

func mixed(subject string, parts ...string) string {
	raw := "From: n@qa.test\r\nTo: " + testUser + "\r\nSubject: " + subject + "\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n"
	for _, p := range parts {
		raw += "--b\r\n" + p + "\r\n"
	}
	return raw + "--b--\r\n"
}

func image(size int) string {
	return "Content-Type: image/png\r\nContent-Transfer-Encoding: base64\r\n\r\n" + strings.Repeat(strings.Repeat("iVBORw0K", 9)+"\r\n", size/74)
}

// What follows an attachment is searched up to the limit. Past it the message
// is counted as not read in full, and paging goes on.
func TestBridgeTextAfterAnAttachment(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	hi, needle := "Content-Type: text/plain\r\n\r\nhi", "Content-Type: text/plain\r\n\r\nneedle"
	named := "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"needle.pdf\"\r\n\r\npdf"
	f.file(t, "INBOX", note("n@qa.test", "oldest", "needle"), at)
	f.file(t, "INBOX", mixed("text after", hi, image(100_000), needle), at)
	f.file(t, "INBOX", mixed("name after", hi, image(100_000), named), at)
	f.file(t, "INBOX", mixed("too long", hi, image(1_200_000), needle), at)
	f.file(t, "INBOX", note("n@qa.test", "long text", strings.Repeat("filler line\r\n", 100_000)+"needle"), at)
	bp := newBridgeCostProxy(t, f)
	got := bp.follow(t, bp.provider(t, f), provider.Query{Text: "needle", Mailbox: "INBOX"}, 10*time.Second, 1)
	if len(got) != 3 || strings.Contains(strings.Join(got, "|"), "long") {
		t.Errorf("got %v", got)
	}
	if bp.incomplete != 2 {
		t.Errorf("%d messages counted as not read in full, want 2", bp.incomplete)
	}
	bp.follow(t, bp.provider(t, f), provider.Query{Text: "needle", Subject: "after", Mailbox: "INBOX"}, 10*time.Second, 1)
	if bp.incomplete != 0 {
		t.Errorf("counted %d messages the subject rules out", bp.incomplete)
	}
}

// Text moose cannot decode is counted, whichever way the decoding fails.
func TestBridgeCountsAShortMessageItCannotDecode(t *testing.T) {
	for name, headers := range map[string]string{
		"broken base64":    "Content-Type: text/plain\r\nContent-Transfer-Encoding: base64\r\n",
		"unknown charset":  "Content-Type: text/plain; charset=x-nothing\r\n",
		"unknown encoding": "Content-Type: text/plain\r\nContent-Transfer-Encoding: x-nothing\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
			f.file(t, "INBOX", "From: a@x.example\r\nTo: b@x.example\r\nSubject: broken\r\nMIME-Version: 1.0\r\n"+headers+"\r\naGVsbG8g!!!!not base64\r\n", time.Now())
			bp := newBridgeCostProxy(t, f)
			if got := bp.follow(t, bp.provider(t, f), provider.Query{Text: "needle", Mailbox: "INBOX"}, 5*time.Second, 1); len(got) != 0 {
				t.Fatalf("hits = %v, want none", got)
			}
			if bp.incomplete != 1 {
				t.Errorf("%d messages counted as not read in full, want 1", bp.incomplete)
			}
		})
	}
}

// A text search covers headers the envelope match does not look at.
func TestBridgeTextSearchCoversHeaders(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	f.file(t, "INBOX", "Reply-To: desk@needle.test\r\n"+note("a@qa.test", "replies", "hi"), time.Now())
	bp := newBridgeCostProxy(t, f)
	if got := bp.follow(t, bp.provider(t, f), provider.Query{Text: "needle.test", Mailbox: "INBOX"}, 5*time.Second, 1); len(got) != 1 {
		t.Errorf("got %v, want the message with that Reply-To", got)
	}
}

// A forwarded message is decoded like any other, and its headers count as text.
func TestBridgeForwardedMessageText(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fwd := func(headers, body string) string {
		return "Content-Type: message/rfc822\r\n\r\nFrom: old@qa.test\r\nSubject: Inner topic\r\nContent-Type: text/plain; charset=utf-8\r\n" + headers + "\r\n" + body
	}
	f.file(t, "INBOX", mixed("b64", fwd("Content-Transfer-Encoding: base64\r\n", base64.StdEncoding.EncodeToString([]byte("secret needle")))), at)
	f.file(t, "INBOX", mixed("qp", fwd("Content-Transfer-Encoding: quoted-printable\r\n", "at the caf=C3=\r\n=A9 to=\r\nday")), at)
	p := newBridgeCostProxy(t, f)
	for text, want := range map[string]string{"needle": "[b64]", "café today": "[qp]", "inner topic": "[qp b64]"} {
		if got := p.follow(t, p.provider(t, f), provider.Query{Text: text, Mailbox: "INBOX"}, 5*time.Second, 1); fmt.Sprint(got) != want {
			t.Errorf("%q: got %v, want %s", text, got, want)
		}
	}
}

// Stepping over UIDs with nothing to read says nothing about the pace, so the
// step after them is no larger than it would have been.
func TestBridgeGapDoesNotGrowTheStep(t *testing.T) {
	shrinkReserve(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 6000; i++ {
		day := at
		if i > 1500 && i < 6000 {
			day = at.AddDate(0, 0, 5) // outside before
		}
		f.file(t, "INBOX", note("n@qa.test", fmt.Sprintf("note %d", i), "x"), day)
	}
	bp := newBridgeCostProxy(t, f)
	bp.perBody = 5 * time.Millisecond
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, err := bp.provider(t, f).Search(cctx, provider.Query{Mailbox: "INBOX", Text: "absent", Before: at.AddDate(0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	pos, err := parseSearchCursor(res.NextCursor, 1)
	if err != nil || pos[0].last > 1400 {
		t.Fatalf("one call reached UID %d, err %v; want well into the 1500 below the gap", pos[0].last, err)
	}
}

// An attachment search loads messages for one header field, so it starts
// small, and asks only about messages the envelope leaves open.
func TestBridgeAttachmentSearchMakesProgress(t *testing.T) {
	shrinkReserve(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 600; i++ {
		f.file(t, "INBOX", note("n@qa.test", fmt.Sprintf("note %d", i), "x"), at)
	}
	bp := newBridgeCostProxy(t, f)
	bp.perBody = 5 * time.Millisecond
	p := bp.provider(t, f)
	bp.follow(t, p, provider.Query{Mailbox: "INBOX", HasAttachment: true, From: "nobody"}, 900*time.Millisecond, 1)
	cctx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	res, err := p.Search(cctx, provider.Query{Mailbox: "INBOX", HasAttachment: true})
	if err != nil {
		t.Fatal(err)
	}
	if pos, err := parseSearchCursor(res.NextCursor, 1); err != nil || pos[0].last > 560 {
		t.Fatalf("one call reached UID %d, err %v", pos[0].last, err)
	}
}
