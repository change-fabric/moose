package smtpimap

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/bounce"
)

func TestSmtpImapFindBounces(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	// email_send_status finds bounces through this interface, so the Proton
	// provider must satisfy it.
	var _ bounce.Finder = p
	notice := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "bounce", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// The fixtures quote this Message-ID and are dated 2026-11-25 12:05 UTC.
	const sentID = "<7f3a9c21d04e4b58a1c2@example.com>"
	sent := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	at := sent.Add(5 * time.Minute)

	// Ordinary mail that quotes the id in its body is not a notice.
	seedPlain(f, "INBOX", "quoting "+sentID, at, imap.FlagSeen)
	f.appendRaw("INBOX", notice("gmail_dsn.eml"), nil, at)
	f.appendRaw("INBOX", notice("unrelated.eml"), nil, at)

	out, err := p.FindBounces(ctx, sent, []string{sentID, "<other@example.com>"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].State != bounce.StateBounced || out[0].Status == "" || out[0].Recipient == "" {
		t.Fatalf("outcomes = %+v, want one bounce for %s", out, sentID)
	}

	// A notice from before the send is not a bounce of it.
	later := sent.Add(time.Hour)
	if out, err := p.FindBounces(ctx, later, []string{sentID}); err != nil || len(out) != 0 {
		t.Fatalf("notice before the send = %+v, %v", out, err)
	}
	// The mailbox still holds all three messages.
	if n := f.count("INBOX"); n != 3 {
		t.Fatalf("inbox = %d messages", n)
	}
	if out, err := p.FindBounces(ctx, sent, nil); err != nil || out != nil {
		t.Fatalf("no ids = %+v, %v", out, err)
	}
}
