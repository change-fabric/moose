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
	for {
		line, err := r.ReadString('\n')
		if strings.Contains(line, " UID SEARCH ") {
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
