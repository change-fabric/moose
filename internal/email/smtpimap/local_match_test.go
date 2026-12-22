package smtpimap

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/provider"
)

// With MatchHeadersLocally a sender or subject search sends no filtered UID
// SEARCH, so a server too slow to run one still answers, page by page.
func TestLocalHeaderMatchPagesWithoutSearch(t *testing.T) {
	defer func(w imap.UID) { searchWindow = w }(searchWindow)
	searchWindow = 4
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	for i := 1; i <= 30; i++ {
		who := "noise@qa.test"
		if i%10 == 0 {
			who = "Pat Payer <pat@inveniam.test>"
		}
		appendPlain(t, f, []byte(fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: Note %d\r\nMessage-ID: <n%d@qa.test>\r\n\r\nbody\r\n", who, testUser, i, i)))
	}
	sp := newSlowSearchProxy(t, f, time.Second, 30)
	cfg := f.config()
	cfg.IMAPPort = sp.port
	cfg.MatchHeadersLocally = true
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	q := provider.Query{From: "INVENIAM", Subject: "note", To: testUser, Mailbox: "INBOX", Limit: 1}
	for {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := p.Search(cctx, q)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, subjects(res.Messages)...)
		if q.Cursor = res.NextCursor; q.Cursor == "" {
			break
		}
	}
	if fmt.Sprint(got) != "[Note 30 Note 20 Note 10]" {
		t.Fatalf("got %v", got)
	}
	if r := sp.seen(); len(r) != 0 {
		t.Fatalf("sent ranged UID SEARCH %v", r)
	}
}
