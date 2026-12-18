package smtpimap

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/provider"
)

// slowSearchProxy is a TLS front for a cleartext fixture that holds each UID
// SEARCH for perUID times the number of UIDs it covers, as a cold Proton
// Bridge does while Gluon reads every message in range.
type slowSearchProxy struct {
	port   int
	perUID time.Duration
	total  int // UIDs a search with no UID range covers
	// slowBox, when set, slows only searches of the mailbox with this name.
	slowBox string
}

var uidRangeRe = regexp.MustCompile(`UID (\d+):(\d+)`)

func newSlowSearchProxy(t *testing.T, f *fixture, perUID time.Duration, total int) *slowSearchProxy {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{f.ca.leaf(t, "localhost")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	sp := &slowSearchProxy{port: ln.Addr().(*net.TCPAddr).Port, perUID: perUID, total: total}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go sp.serve(c, f.imapPort)
		}
	}()
	return sp
}

func (sp *slowSearchProxy) serve(c net.Conn, backend int) {
	defer c.Close()
	b, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(backend)))
	if err != nil {
		return
	}
	defer b.Close()
	go func() { _, _ = io.Copy(c, b) }()
	r := bufio.NewReader(c)
	cur := ""
	for {
		line, err := r.ReadString('\n')
		if strings.Contains(line, " EXAMINE ") || strings.Contains(line, " SELECT ") {
			cur = line
		}
		if strings.Contains(line, " UID SEARCH ") && (sp.slowBox == "" || strings.Contains(cur, sp.slowBox)) {
			n := sp.total
			if m := uidRangeRe.FindStringSubmatch(line); m != nil {
				lo, _ := strconv.Atoi(m[1])
				hi, _ := strconv.Atoi(m[2])
				n = hi - lo + 1
			}
			time.Sleep(time.Duration(n) * sp.perUID)
		}
		if _, werr := io.WriteString(b, line); werr != nil || err != nil {
			return
		}
	}
}

// TestColdSearchReturnsNewestHitsAndCursor: a search a cold Bridge cannot
// finish over the whole mailbox before the deadline returns the newest hits
// it found, with a cursor that pages on to the rest.
func TestColdSearchReturnsNewestHitsAndCursor(t *testing.T) {
	defer func(w imap.UID, r time.Duration) { searchWindow, searchReserve = w, r }(searchWindow, searchReserve)
	searchWindow, searchReserve = 10, 100*time.Millisecond

	const total = 60
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	for i := 1; i <= total; i++ {
		raw := fmt.Sprintf("From: n@qa.test\r\nTo: %s\r\nSubject: note %d\r\nMessage-ID: <n%d@qa.test>\r\n\r\nbody %d\r\n", testUser, i, i, i)
		appendPlain(t, f, []byte(raw))
	}
	sp := newSlowSearchProxy(t, f, 20*time.Millisecond, total) // whole box: 1.2s
	cfg := f.config()
	cfg.IMAPPort = sp.port
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	cctx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	res, err := p.Search(cctx, provider.Query{Subject: "note", Limit: 50})
	if err != nil {
		t.Fatalf("search on a cold mailbox: %v", err)
	}
	if len(res.Messages) == 0 || res.NextCursor == "" {
		t.Fatalf("got %d messages, cursor %q; want the newest hits and a cursor", len(res.Messages), res.NextCursor)
	}
	if res.Messages[0].Subject != "note 60" {
		t.Errorf("first hit %q, want the newest", res.Messages[0].Subject)
	}

	// Paging on reaches every message exactly once.
	seen := map[string]bool{}
	for _, m := range res.Messages {
		seen[m.Subject] = true
	}
	for cursor := res.NextCursor; cursor != ""; {
		pctx, pcancel := context.WithTimeout(ctx, 900*time.Millisecond)
		page, err := p.Search(pctx, provider.Query{Subject: "note", Limit: 50, Cursor: cursor})
		pcancel()
		if err != nil {
			t.Fatalf("next page: %v", err)
		}
		for _, m := range page.Messages {
			if seen[m.Subject] {
				t.Fatalf("%q returned twice", m.Subject)
			}
			seen[m.Subject] = true
		}
		cursor = page.NextCursor
	}
	if len(seen) != total {
		t.Fatalf("paging reached %d of %d messages", len(seen), total)
	}
}

func (f *fixture) slowProvider(t *testing.T, sp *slowSearchProxy) *Provider {
	t.Helper()
	cfg := f.config()
	cfg.IMAPPort = sp.port
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestUnscopedSearchSkipsAllMail: with no mailbox a search reads INBOX and
// Sent, merged newest first, and never the huge All Mail that a cold Bridge
// cannot search in time. Naming All Mail still searches it.
func TestUnscopedSearchSkipsAllMail(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	if err := f.user.Create("All Mail", nil); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	seedClear(t, f, "INBOX", "spinach received", at)
	seedClear(t, f, "Sent", "spinach sent", at.Add(time.Hour), imap.FlagSeen)
	for i := 0; i < 40; i++ {
		seedClear(t, f, "All Mail", fmt.Sprintf("filler %d", i), at)
	}
	sp := newSlowSearchProxy(t, f, 100*time.Millisecond, 40) // All Mail: 4s
	sp.slowBox = "All Mail"
	p := f.slowProvider(t, sp)

	cctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	res, err := p.Search(cctx, provider.Query{Text: "spinach"})
	if err != nil {
		t.Fatalf("unscoped search: %v", err)
	}
	var got []string
	for _, m := range res.Messages {
		got = append(got, m.Subject)
	}
	if strings.Join(got, "|") != "spinach sent|spinach received" || res.Partial || res.NextCursor != "" {
		t.Fatalf("got %v partial=%v cursor=%q; want sent then received, complete", got, res.Partial, res.NextCursor)
	}

	nctx, ncancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer ncancel()
	res, err = p.Search(nctx, provider.Query{Text: "spinach", Mailbox: "All Mail"})
	if err != nil || !res.Partial || res.NextCursor == "" {
		t.Fatalf("named All Mail: %+v, %v; want a partial page with a cursor", res, err)
	}
}

// TestStuckStageReturnsPartialNotTimeout: when the first stage cannot finish
// inside the budget the search abandons it and returns a partial page with a
// cursor (not an error), and the retry starts with a smaller stage so it
// makes progress instead of redoing the same cold work.
func TestStuckStageReturnsPartialNotTimeout(t *testing.T) {
	defer func(w imap.UID, r time.Duration) { searchWindow, searchReserve = w, r }(searchWindow, searchReserve)
	searchWindow, searchReserve = 100, 100*time.Millisecond

	const total = 100
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	for i := 1; i <= total; i++ {
		seedClear(t, f, "INBOX", fmt.Sprintf("note %d", i), time.Date(2026, 3, 2, 0, i, 0, 0, time.UTC))
	}
	sp := newSlowSearchProxy(t, f, 10*time.Millisecond, total) // first stage: 1s
	p := f.slowProvider(t, sp)

	cctx, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer cancel()
	res, err := p.Search(cctx, provider.Query{Subject: "note", Limit: 5})
	if err != nil {
		t.Fatalf("stuck first stage: %v; want a partial page", err)
	}
	if !res.Partial || res.NextCursor == "" || len(res.Messages) != 0 {
		t.Fatalf("got %d messages partial=%v cursor=%q; want none, partial, with a cursor", len(res.Messages), res.Partial, res.NextCursor)
	}

	rctx, rcancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer rcancel()
	res, err = p.Search(rctx, provider.Query{Subject: "note", Limit: 5, Cursor: res.NextCursor})
	if err != nil || len(res.Messages) != 5 || res.Messages[0].Subject != "note 100" {
		t.Fatalf("retry: %d messages, %v; want the newest five after a smaller first stage", len(res.Messages), err)
	}
}

// seedClear files a plain message in box on a fixture that serves IMAP in
// the clear. at is the message's Date header.
func seedClear(t *testing.T, f *fixture, box, subject string, at time.Time, _ ...imap.Flag) {
	t.Helper()
	raw := "From: Bob <bob@qa.test>\r\nTo: " + testUser + "\r\nSubject: " + subject + "\r\nDate: " + at.Format(time.RFC1123Z) +
		"\r\nMessage-ID: <" + strings.ReplaceAll(subject, " ", "-") + "@qa.test>\r\n\r\nbody of " + subject + "\r\n"
	appendPlainIn(t, f, box, []byte(raw))
}

// TestMergedSearchIsDateOrderedAcrossUIDOrder: a mailbox is read newest UID
// first, which need not be newest Date first (a message filed late keeps an
// old Date). The merged page is ordered by Date, not by each mailbox's UID
// order.
func TestMergedSearchIsDateOrderedAcrossUIDOrder(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	seedClear(t, f, "INBOX", "kiwi newer date lower uid", at.Add(time.Hour))
	seedClear(t, f, "INBOX", "kiwi older date higher uid", at)
	seedClear(t, f, "Sent", "kiwi sent", at.Add(30*time.Minute))
	res, err := f.slowProvider(t, newSlowSearchProxy(t, f, 0, 10)).Search(ctx, provider.Query{Text: "kiwi"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range res.Messages {
		got = append(got, m.Subject)
	}
	want := "kiwi newer date lower uid|kiwi sent|kiwi older date higher uid"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %v; want %s", got, want)
	}
}
