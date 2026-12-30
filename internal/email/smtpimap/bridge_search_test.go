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

	mu       sync.Mutex
	searches []string
	fetched  []int // UIDs asked for by envelope FETCHes
	calls    int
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
	if env {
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
	for bp.calls = 1; ; bp.calls++ {
		cctx, cancel := context.WithTimeout(ctx, budget)
		res, err := p.Search(cctx, q)
		cancel()
		if err != nil {
			t.Fatalf("call %d: %v", bp.calls, err)
		}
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
