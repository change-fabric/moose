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
	"sync"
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
	// minSlow, when set, slows only searches covering more UIDs than this.
	minSlow int
	// dieOnSlow closes the listener when a slow search starts, so a
	// reconnect after the client abandons it fails.
	dieOnSlow bool
	ln        net.Listener

	mu     sync.Mutex
	ranges [][2]int // UID range of each ranged search, in arrival order
}

func (sp *slowSearchProxy) seen() [][2]int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return append([][2]int(nil), sp.ranges...)
}

var uidRangeRe = regexp.MustCompile(`UID (\d+):(\d+)`)

func newSlowSearchProxy(t *testing.T, f *fixture, perUID time.Duration, total int) *slowSearchProxy {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{f.ca.leaf(t, "localhost")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	sp := &slowSearchProxy{port: ln.Addr().(*net.TCPAddr).Port, perUID: perUID, total: total, ln: ln}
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
				sp.mu.Lock()
				sp.ranges = append(sp.ranges, [2]int{lo, hi})
				sp.mu.Unlock()
			}
			if n > sp.minSlow {
				if sp.dieOnSlow {
					_ = sp.ln.Close()
				}
				time.Sleep(time.Duration(n) * sp.perUID)
			}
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
	searchWindow, searchReserve = 25, 100*time.Millisecond

	const total = 150
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	for i := 1; i <= total; i++ {
		raw := fmt.Sprintf("From: n@qa.test\r\nTo: %s\r\nSubject: note %d\r\nMessage-ID: <n%d@qa.test>\r\n\r\nbody %d\r\n", testUser, i, i, i)
		appendPlain(t, f, []byte(raw))
	}
	sp := newSlowSearchProxy(t, f, 10*time.Millisecond, total) // whole box: 1.5s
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
	if res.Messages[0].Subject != "note 150" {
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

func subjects(ms []provider.Message) (out []string) {
	for _, m := range ms {
		out = append(out, m.Subject)
	}
	return out
}

// TestCutRangeIsDroppedAndRetriedAtAQuarter: a stage cut by the deadline
// returns no hits of its own, and the call that follows the cursor first
// searches a quarter of the cut range, from its top. Across the cut page and
// every later page no message repeats and none is skipped.
func TestCutRangeIsDroppedAndRetriedAtAQuarter(t *testing.T) {
	defer func(w imap.UID, r time.Duration) { searchWindow, searchReserve = w, r }(searchWindow, searchReserve)
	searchWindow, searchReserve = 100, 100*time.Millisecond

	const total = 100
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	for i := 1; i <= total; i++ {
		seedClear(t, f, "INBOX", fmt.Sprintf("note %d", i), time.Date(2026, 3, 2, 0, i, 0, 0, time.UTC))
	}
	sp := newSlowSearchProxy(t, f, 10*time.Millisecond, total)
	sp.minSlow = 99 // only the whole 1:100 stage is slow (1s)
	p := f.slowProvider(t, sp)

	cctx, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer cancel()
	res, err := p.Search(cctx, provider.Query{Subject: "note", Limit: 10})
	if err != nil || !res.Partial || res.NextCursor == "" || len(res.Messages) != 0 {
		t.Fatalf("cut page: %d messages partial=%v cursor=%q err=%v", len(res.Messages), res.Partial, res.NextCursor, err)
	}
	if got := sp.seen(); len(got) != 1 || got[0] != [2]int{1, 100} {
		t.Fatalf("first call searched %v; want the one range 1:100", got)
	}

	seen := map[string]bool{}
	for cursor := res.NextCursor; cursor != ""; {
		page, err := p.Search(ctx, provider.Query{Subject: "note", Limit: 10, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Messages {
			if seen[m.Subject] {
				t.Fatalf("%q returned twice", m.Subject)
			}
			seen[m.Subject] = true
		}
		cursor = page.NextCursor
	}
	if got := sp.seen(); len(got) < 2 || got[1] != [2]int{76, 100} {
		t.Fatalf("retry searched %v; want a quarter (76:100) of the cut 1:100 first", got)
	}
	for i := 1; i <= total; i++ {
		if !seen[fmt.Sprintf("note %d", i)] {
			t.Fatalf("note %d was skipped", i)
		}
	}
}

// TestMergedPagingAcrossInboxAndSentWithCuts: hits in INBOX and Sent with
// interleaved dates, and a deadline that cuts a stage in each, still page to
// the end with every message exactly once and each page newest first.
func TestMergedPagingAcrossInboxAndSentWithCuts(t *testing.T) {
	defer func(w imap.UID, r time.Duration) { searchWindow, searchReserve = w, r }(searchWindow, searchReserve)
	searchWindow, searchReserve = 10, 100*time.Millisecond

	const per = 60
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	base := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	for i := 1; i <= per; i++ {
		seedClear(t, f, "INBOX", fmt.Sprintf("in %d", i), base.Add(time.Duration(2*i)*time.Minute))
		seedClear(t, f, "Sent", fmt.Sprintf("out %d", i), base.Add(time.Duration(2*i+1)*time.Minute))
	}
	sp := newSlowSearchProxy(t, f, 50*time.Millisecond, 2*per)
	sp.minSlow = 30 // the 40 UID second stage is slow (2s)
	p := f.slowProvider(t, sp)

	seen := map[string]bool{}
	cuts := 0
	var last time.Time
	cursor := ""
	for page := 0; page < 30; page++ {
		pctx, pcancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		res, err := p.Search(pctx, provider.Query{Subject: "", Text: "body", Limit: 20, Cursor: cursor})
		pcancel()
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		if res.Partial {
			cuts++
		}
		for i, m := range res.Messages {
			if seen[m.Subject] {
				t.Fatalf("%q returned twice", m.Subject)
			}
			seen[m.Subject] = true
			if i > 0 && m.Date.After(res.Messages[i-1].Date) {
				t.Fatalf("page %d not newest first at %q", page, m.Subject)
			}
			if !last.IsZero() && m.Date.After(last) {
				t.Fatalf("%q is newer than an earlier page's last hit", m.Subject)
			}
		}
		if n := len(res.Messages); n > 0 {
			last = res.Messages[n-1].Date
		}
		if cursor = res.NextCursor; cursor == "" {
			break
		}
	}
	if cuts == 0 {
		t.Fatal("no call was cut; the test does not exercise the merge cursor under a cut")
	}
	if len(seen) != 2*per || cursor != "" {
		t.Fatalf("paging reached %d of %d messages, cursor %q", len(seen), 2*per, cursor)
	}
}

// TestDeadlineShorterThanReserveEndsPaging: when the budget is gone before
// any step can start, the search returns partial with no cursor instead of
// one that sends the caller round again.
func TestDeadlineShorterThanReserveEndsPaging(t *testing.T) {
	defer func(r time.Duration) { searchReserve = r }(searchReserve)
	searchReserve = 800 * time.Millisecond
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	seedClear(t, f, "INBOX", "note 1", time.Date(2026, 3, 2, 0, 1, 0, 0, time.UTC))
	p := f.slowProvider(t, newSlowSearchProxy(t, f, 0, 1))
	cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	res, err := p.Search(cctx, provider.Query{Subject: "note"})
	if err != nil || !res.Partial || res.NextCursor != "" {
		t.Fatalf("got partial=%v cursor=%q err=%v; want partial and no cursor", res.Partial, res.NextCursor, err)
	}
}

// TestStageThatNeverFinishesEndsPaging: a stage that cannot finish even at
// the smallest window ends the cursor chain, so a client following cursors
// stops.
func TestStageThatNeverFinishesEndsPaging(t *testing.T) {
	defer func(w imap.UID, r time.Duration) { searchWindow, searchReserve = w, r }(searchWindow, searchReserve)
	searchWindow, searchReserve = 100, 50*time.Millisecond
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	for i := 1; i <= 100; i++ {
		seedClear(t, f, "INBOX", fmt.Sprintf("note %d", i), time.Date(2026, 3, 2, 0, i, 0, 0, time.UTC))
	}
	p := f.slowProvider(t, newSlowSearchProxy(t, f, 100*time.Millisecond, 100)) // 25 UIDs: 2.5s
	cursor, calls := "", 0
	for ; calls < 8; calls++ {
		cctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		res, err := p.Search(cctx, provider.Query{Subject: "note", Cursor: cursor})
		cancel()
		if err != nil || !res.Partial {
			t.Fatalf("call %d: partial=%v err=%v", calls, res.Partial, err)
		}
		if cursor = res.NextCursor; cursor == "" {
			break
		}
	}
	if cursor != "" {
		t.Fatalf("still handed a cursor after %d calls", calls)
	}
}

// TestLostConnectionKeepsEarlierHits: a cut stage whose reconnect fails
// returns the hits of the mailbox searched before it, as partial, not an
// error from fetching on the dead connection.
func TestLostConnectionKeepsEarlierHits(t *testing.T) {
	defer func(w imap.UID, r time.Duration) { searchWindow, searchReserve = w, r }(searchWindow, searchReserve)
	searchWindow, searchReserve = 10, 100*time.Millisecond
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	at := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	seedClear(t, f, "INBOX", "note inbox", at)
	for i := 1; i <= 60; i++ {
		seedClear(t, f, "Sent", fmt.Sprintf("note %d", i), at.Add(time.Duration(i)*time.Minute))
	}
	sp := newSlowSearchProxy(t, f, 50*time.Millisecond, 61)
	sp.slowBox, sp.minSlow, sp.dieOnSlow = "Sent", 30, true
	p := f.slowProvider(t, sp)
	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	res, err := p.Search(cctx, provider.Query{Subject: "note"})
	if err != nil {
		t.Fatalf("search after a lost connection: %v; want the earlier hits", err)
	}
	if !res.Partial || len(res.Messages) != 1 || res.Messages[0].Subject != "note inbox" {
		t.Fatalf("got %v partial=%v; want the inbox hit, partial", subjects(res.Messages), res.Partial)
	}
}
