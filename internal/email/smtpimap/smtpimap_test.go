package smtpimap

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
)

var ctx = context.Background()

func approved(t *testing.T, subject, body string, bcc ...string) []byte {
	t.Helper()
	raw, err := mailmsg.Build(mailmsg.Message{From: testUser, To: []string{"bob@qa.test"}, Bcc: bcc, Subject: subject, Body: body},
		time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestNotANativeSender(t *testing.T) {
	p := newFixture(t).provider()
	if _, ok := any(p).(provider.NativeSender); ok {
		t.Fatal("smtpimap must not implement provider.NativeSender")
	}
	c := p.Capabilities()
	if c.NativeDraftSend || c.Threads || c.Labels || c.SearchDialect != provider.DialectNone {
		t.Fatalf("capabilities = %+v", c)
	}
}

func TestNewValidates(t *testing.T) {
	good := Config{SMTPHost: "h", SMTPPort: 587, IMAPHost: "h", IMAPPort: 993, Username: "u", Password: "p", Address: "Alice <alice@qa.test>"}
	p, err := New(good)
	if err != nil || p.cfg.Address != "alice@qa.test" {
		t.Fatalf("New = %v, %v", p, err)
	}
	for name, mut := range map[string]func(*Config){
		"no smtp host": func(c *Config) { c.SMTPHost = "" },
		"no imap host": func(c *Config) { c.IMAPHost = "" },
		"bad port":     func(c *Config) { c.IMAPPort = 70000 },
		"zero port":    func(c *Config) { c.SMTPPort = 0 },
		"no password":  func(c *Config) { c.Password = "" },
		"bad address":  func(c *Config) { c.Address = "not an address" },
	} {
		c := good
		mut(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: New accepted %+v", name, c)
		}
	}
}

// ---- TLS policy ----

func TestRefusesWithoutStartTLS(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.noSTARTTLS = true })
	_, err := f.provider().SendDraft(ctx, approved(t, "s", "b"), "")
	if !errors.Is(err, ErrStartTLSRequired) {
		t.Fatalf("err = %v, want ErrStartTLSRequired", err)
	}
	if n := f.auths(); n != 0 {
		t.Fatalf("the server saw %d AUTH attempts; a credential must never be sent before STARTTLS", n)
	}
	if n := len(f.deliveries()); n != 0 {
		t.Fatalf("delivered %d messages", n)
	}
}

func TestRefusesWrongCertificate(t *testing.T) {
	other := newCA(t) // a CA the provider does not trust
	otherCert := other.leaf(t, "localhost")
	for name, opt := range map[string]func(*fixtureOpts){
		"untrusted issuer": func(o *fixtureOpts) { o.serverCert = &otherCert },
		"wrong hostname":   func(o *fixtureOpts) { o.certNames = []string{"wrong.example"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, opt)
			p := f.provider()
			if _, err := p.SendDraft(ctx, approved(t, "s", "b"), ""); err == nil || errors.Is(err, provider.ErrAuth) || !strings.Contains(err.Error(), "certificate") {
				t.Fatalf("SendDraft err = %v, want a certificate failure", err)
			}
			if n := f.auths(); n != 0 {
				t.Fatalf("AUTH attempted %d times over an unverified connection", n)
			}
			if _, err := p.ListMailboxes(ctx); err == nil || !strings.Contains(err.Error(), "certificate") {
				t.Fatalf("ListMailboxes err = %v, want a certificate failure", err)
			}
		})
	}
}

func TestRefusesTLS11(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.maxTLS = tls.VersionTLS11 })
	p := f.provider()
	if _, err := p.SendDraft(ctx, approved(t, "s", "b"), ""); err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("SMTP over TLS 1.1: err = %v, want a protocol version failure", err)
	}
	if f.auths() != 0 {
		t.Fatal("AUTH attempted over TLS 1.1")
	}
	if _, err := p.ListMailboxes(ctx); err == nil {
		t.Fatal("IMAPS over TLS 1.1 was accepted")
	}
}

// ---- submission ----

func TestBccNotInSubmittedHeaders(t *testing.T) {
	f := newFixture(t)
	raw := approved(t, "Hello", "body text", "secret@qa.test")
	if !bytes.Contains(raw, []byte("Bcc:")) {
		t.Fatalf("test setup: message has no Bcc header:\n%s", raw)
	}
	if _, err := f.provider().SendDraft(ctx, raw, ""); err != nil {
		t.Fatal(err)
	}
	got := f.deliveries()
	if len(got) != 1 {
		t.Fatalf("deliveries = %d", len(got))
	}
	if bytes.Contains(bytes.ToLower(got[0].data), []byte("bcc")) || bytes.Contains(got[0].data, []byte("secret@qa.test")) {
		t.Errorf("the Bcc header went on the wire:\n%s", got[0].data)
	}
	want := map[string]bool{"bob@qa.test": true, "secret@qa.test": true}
	for _, r := range got[0].rcpts {
		delete(want, r)
	}
	if len(want) != 0 || got[0].from != testUser {
		t.Errorf("envelope from %q to %v lacks %v", got[0].from, got[0].rcpts, want)
	}
	// The sender's own Sent copy keeps the Bcc line.
	if n := f.count("Sent"); n != 1 {
		t.Fatalf("Sent holds %d messages, want 1", n)
	}
}

func TestStripBccKeepsEverythingElse(t *testing.T) {
	raw := []byte("From: a@x\r\nBcc: one@x,\r\n two@x\r\nTo: b@x\r\nBccx: keep\r\nSubject: s\r\n\r\nBcc: in the body stays\r\n")
	want := "From: a@x\r\nTo: b@x\r\nBccx: keep\r\nSubject: s\r\n\r\nBcc: in the body stays\r\n"
	if got := string(stripBcc(raw)); got != want {
		t.Fatalf("stripBcc = %q, want %q", got, want)
	}
	lf := []byte("To: b@x\nbcc: c@x\n\nbody\n")
	if got := string(stripBcc(lf)); got != "To: b@x\n\nbody\n" {
		t.Fatalf("stripBcc(lf) = %q", got)
	}
	if got := stripBcc([]byte("no header break")); string(got) != "no header break" {
		t.Fatalf("stripBcc without a break = %q", got)
	}
}

func TestRecipientRejectIsErrSendRejected(t *testing.T) {
	f := newFixture(t)
	f.setMode(providertest.FailSendRejected)
	_, err := f.provider().SendDraft(ctx, approved(t, "s", "b"), "")
	if !errors.Is(err, provider.ErrSendRejected) || !errors.Is(err, provider.ErrRejected) {
		t.Fatalf("err = %v, want ErrSendRejected and ErrRejected", err)
	}
	if n := f.count("Sent"); n != 0 {
		t.Fatalf("a rejected send left %d messages in Sent", n)
	}
}

func TestLostResponseAfterDataIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.setMode(providertest.FailSendResponseLost)
	_, err := f.provider().SendDraft(ctx, approved(t, "s", "b"), "")
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, definite := range []error{provider.ErrSendRejected, provider.ErrRejected, provider.ErrAuth} {
		if errors.Is(err, definite) {
			t.Fatalf("err %v is definite (%v) but the message was delivered", err, definite)
		}
	}
	if n := len(f.deliveries()); n != 1 {
		t.Fatalf("deliveries = %d, want exactly 1 (never resent)", n)
	}
	if n := f.count("Sent"); n != 0 {
		t.Fatalf("an unknown outcome must not file a Sent copy, found %d", n)
	}
}

func TestSendRefusesUnsendableMessages(t *testing.T) {
	p := newFixture(t).provider()
	for name, raw := range map[string][]byte{
		"no recipients": []byte("From: a@x\r\nSubject: s\r\n\r\nb\r\n"),
		"bad To":        []byte("From: a@x\r\nTo: <<<\r\nSubject: s\r\n\r\nb\r\n"),
		"not a message": []byte(""),
	} {
		if _, err := p.SendDraft(ctx, raw, ""); !errors.Is(err, provider.ErrRejected) {
			t.Errorf("%s: err = %v, want ErrRejected", name, err)
		}
	}
}

func TestSendWithoutMessageIDReturnsDigestID(t *testing.T) {
	p := newFixture(t).provider()
	raw := approved(t, "s", "b")
	a, err := p.SendDraft(ctx, raw, "")
	if err != nil || !strings.HasSuffix(a.MessageID, "@smtpimap.moose>") || a.ThreadID == "" {
		t.Fatalf("sent = %+v, err %v", a, err)
	}
	withID := append([]byte("Message-ID: <fixed@qa.test>\r\n"), raw...)
	b, err := p.SendDraft(ctx, withID, "")
	if err != nil || b.MessageID != "<fixed@qa.test>" {
		t.Fatalf("sent = %+v, err %v", b, err)
	}
}

func TestFailedSentCopyDoesNotFailTheSend(t *testing.T) {
	f := newFixture(t)
	f.mu.Lock()
	f.sentAppendFails = true
	f.mu.Unlock()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(io.Discard)
	if _, err := f.provider().SendDraft(ctx, approved(t, "s", "b"), ""); err != nil {
		t.Fatalf("a failed Sent copy failed the send: %v", err)
	}
	if n := len(f.deliveries()); n != 1 {
		t.Fatalf("deliveries = %d", n)
	}
	if !strings.Contains(logs.String(), "acct-test") || strings.Contains(logs.String(), testPass) {
		t.Fatalf("log = %q, want the account id and no secrets", logs.String())
	}
}

func TestSentCopyIsSeenAndExact(t *testing.T) {
	f := newFixture(t)
	raw := approved(t, "kept", "b", "hidden@qa.test")
	if _, err := f.provider().SendDraft(ctx, raw, ""); err != nil {
		t.Fatal(err)
	}
	c := f.client()
	if _, err := c.Select("Sent", &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		t.Fatal(err)
	}
	var set imap.UIDSet
	set.AddRange(1, 0)
	bufs, err := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil || len(bufs) != 1 {
		t.Fatalf("fetch = %v, %v", bufs, err)
	}
	if !hasFlag(bufs[0].Flags, imap.FlagSeen) || !bytes.Equal(bufs[0].BodySection[0].Bytes, raw) {
		t.Fatalf("Sent copy flags %v, bytes equal %v", bufs[0].Flags, bytes.Equal(bufs[0].BodySection[0].Bytes, raw))
	}
}

func TestSMTPErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		text string
		want time.Duration
	}{{"Retry-After: 30", 30 * time.Second}, {"retry after 7 seconds", 7 * time.Second}, {"slow down", 0}} {
		if got := retryAfterHint(tc.text); got != tc.want {
			t.Errorf("retryAfterHint(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := mapSMTP(cctx, "data", errors.New("boom")); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled err = %v", err)
	}
	if err := mapIMAP(cctx, errors.New("boom")); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled imap err = %v", err)
	}
	if mapIMAP(ctx, nil) != nil {
		t.Error("mapIMAP(nil) != nil")
	}
	if err := mapIMAP(ctx, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeNonExistent, Text: "x"}); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("NONEXISTENT err = %v", err)
	}
	if err := mapIMAP(ctx, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "x"}); err == nil || errors.Is(err, provider.ErrNotFound) {
		t.Errorf("plain NO err = %v", err)
	}
}

// ---- reading ----

func seedPlain(f *fixture, box, subject string, at time.Time, flags ...imap.Flag) string {
	raw := []byte("From: Bob <bob@qa.test>\r\nTo: " + testUser + "\r\nSubject: " + subject + "\r\nDate: " + at.Format(time.RFC1123Z) +
		"\r\nMessage-ID: <" + strings.ReplaceAll(subject, " ", "-") + "@qa.test>\r\n\r\nbody of " + subject + "\r\n")
	id, _ := f.appendRaw(box, raw, flags, at)
	return id
}

func TestUIDValidityChangeIsNotFound(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	id := seedPlain(f, "Trash", "old", time.Now(), imap.FlagSeen)
	if _, err := p.GetMessage(ctx, id); err != nil {
		t.Fatalf("before: %v", err)
	}
	// Deleting and recreating a mailbox gives it a new UIDVALIDITY, and the
	// same UID names a different (here: no) message.
	if err := f.user.Delete("Trash"); err != nil {
		t.Fatal(err)
	}
	if err := f.user.Create("Trash", nil); err != nil {
		t.Fatal(err)
	}
	seedPlain(f, "Trash", "new", time.Now(), imap.FlagSeen)
	if _, err := p.GetMessage(ctx, id); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("after UIDVALIDITY change: err = %v, want ErrNotFound", err)
	}
	if _, _, err := p.OpenAttachment(ctx, id, "2"); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("attachment after UIDVALIDITY change: err = %v, want ErrNotFound", err)
	}
}

func TestGetMessageDoesNotSetSeen(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	id := seedPlain(f, "INBOX", "unread one", time.Now())
	for i := 0; i < 2; i++ {
		m, err := p.GetMessage(ctx, id)
		if err != nil || !m.Unread || !strings.Contains(m.BodyText, "body of unread one") {
			t.Fatalf("read %d: %+v, %v", i, m, err)
		}
	}
	res, err := p.Search(ctx, provider.Query{Unread: true})
	if err != nil || len(res.Messages) != 1 || res.Messages[0].ID != id {
		t.Fatalf("unread search after two reads = %+v, %v", res, err)
	}
	// Look only at what the client sent: FETCH commands, not the server's
	// echoed "* n FETCH (... BODY[] ...)" data lines.
	fetches := 0
	for _, line := range strings.Split(strings.ToUpper(f.imapWire.String()), "\n") {
		if strings.HasPrefix(line, "*") || !strings.Contains(line, " FETCH ") {
			continue
		}
		fetches++
		if strings.Contains(line, "BODY[") || strings.Contains(line, "RFC822") && !strings.Contains(line, "RFC822.SIZE") {
			t.Errorf("a FETCH that sets \\Seen: %q", line)
		}
	}
	if fetches == 0 || !strings.Contains(strings.ToUpper(f.imapWire.String()), "BODY.PEEK[") {
		t.Fatalf("no BODY.PEEK fetch seen on the wire (fetches=%d)", fetches)
	}
}

func TestSearchFiltersAndPaging(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	day := func(d int) time.Time { return time.Date(2026, 3, d, 12, 0, 0, 0, time.UTC) }
	seedPlain(f, "INBOX", "alpha report", day(1), imap.FlagSeen)
	seedPlain(f, "INBOX", "beta report", day(5))
	seedPlain(f, "INBOX", "gamma note", day(9), imap.FlagSeen)
	ids := func(q provider.Query) []string {
		t.Helper()
		res, err := p.Search(ctx, q)
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		var out []string
		for _, m := range res.Messages {
			out = append(out, m.Subject)
		}
		return out
	}
	eq := func(name string, got []string, want ...string) {
		t.Helper()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	eq("subject", ids(provider.Query{Subject: "report"}), "beta report", "alpha report")
	eq("from", ids(provider.Query{From: "bob@qa"}), "gamma note", "beta report", "alpha report")
	eq("to", ids(provider.Query{To: testUser}), "gamma note", "beta report", "alpha report")
	eq("text", ids(provider.Query{Text: "body of gamma"}), "gamma note")
	eq("unread", ids(provider.Query{Unread: true}), "beta report")
	eq("after", ids(provider.Query{After: day(4)}), "gamma note", "beta report")
	eq("before", ids(provider.Query{Before: day(4)}), "alpha report")
	eq("none", ids(provider.Query{Text: "no such words"}))
	eq("named mailbox", ids(provider.Query{Mailbox: "INBOX", Subject: "gamma"}), "gamma note")
	if _, err := p.Search(ctx, provider.Query{Mailbox: "NoSuchFolder"}); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("unknown mailbox err = %v", err)
	}
	if _, err := p.Search(ctx, provider.Query{Mailbox: provider.MailboxSpam}); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("a role with no mailbox err = %v", err)
	}
	// Cursors.
	first, err := p.Search(ctx, provider.Query{Limit: 1})
	if err != nil || len(first.Messages) != 1 || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	if _, err := p.Search(ctx, provider.Query{Cursor: "garbage"}); !errors.Is(err, provider.ErrInvalidQuery) {
		t.Errorf("garbage cursor err = %v", err)
	}
	if _, err := p.Search(ctx, provider.Query{Cursor: "v1.99999.5"}); !errors.Is(err, provider.ErrInvalidQuery) {
		t.Errorf("stale cursor err = %v", err)
	}
	if res, err := p.Search(ctx, provider.Query{Cursor: encodeCursor(1, 1)}); err != nil || len(res.Messages) != 0 {
		t.Errorf("cursor at the first UID = %+v, %v", res, err)
	}
}

// A search with no mailbox reads the all-mail mailbox when there is one, so
// a message the account sent (filed in Sent and All Mail, as Proton Mail
// Bridge files it) is found, not only INBOX mail.
func TestSearchWithoutMailboxFindsSentMail(t *testing.T) {
	f := newFixture(t)
	if err := f.user.Create("All Mail", nil); err != nil {
		t.Fatal(err)
	}
	p := f.provider()
	at := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	seedPlain(f, "INBOX", "received note", at)
	seedPlain(f, "All Mail", "received note", at)
	seedPlain(f, "Sent", "outgoing note", at.Add(time.Hour), imap.FlagSeen)
	seedPlain(f, "All Mail", "outgoing note", at.Add(time.Hour), imap.FlagSeen)
	res, err := p.Search(ctx, provider.Query{Subject: "note"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range res.Messages {
		got = append(got, m.Subject)
	}
	if strings.Join(got, "|") != "outgoing note|received note" {
		t.Fatalf("search with no mailbox = %v, want the sent and the received note", got)
	}
	// A named mailbox still reads only that mailbox.
	res, err = p.Search(ctx, provider.Query{Mailbox: provider.MailboxInbox, Subject: "note"})
	if err != nil || len(res.Messages) != 1 || res.Messages[0].Subject != "received note" {
		t.Fatalf("INBOX search = %+v, %v", res, err)
	}
}

func TestSearchHasAttachment(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	s := &seeder{f: f, roots: map[string]string{}}
	plain := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxInbox, From: provider.Address{Email: "bob@qa.test"}, To: []provider.Address{{Email: testUser}}, Subject: "plain", Body: "x", Date: time.Now()})
	with := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxInbox, From: provider.Address{Email: "bob@qa.test"}, To: []provider.Address{{Email: testUser}}, Subject: "with", Body: "x", Date: time.Now(),
		Attachment: &providertest.SeedAttachment{Filename: "a.pdf", MIMEType: "application/pdf", Data: []byte("pdf")}})
	res, err := p.Search(ctx, provider.Query{HasAttachment: true})
	if err != nil || len(res.Messages) != 1 || res.Messages[0].ID != with.ID || !res.Messages[0].HasAttachments {
		t.Fatalf("has-attachment search = %+v, %v (plain was %s)", res, err, plain.ID)
	}
}

func TestMessageParsing(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	raw := "From: =?UTF-8?Q?Jos=C3=A9?= <jose@qa.test>\r\nTo: a@qa.test, \"B, C\" <b@qa.test>\r\nCc: c@qa.test\r\nSubject: =?ISO-8859-1?Q?caf=E9?=\r\n" +
		"Date: Wed, 04 Mar 2026 09:00:00 +0000\r\nMessage-ID: <m1@qa.test>\r\nReferences: <root@qa.test> <mid@qa.test>\r\nIn-Reply-To: <mid@qa.test>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=alt\r\n\r\n--alt\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\ncaf=E9 au lait\r\n" +
		"--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>caf\xc3\xa9 html</p>\r\n--alt--\r\n"
	id, _ := f.appendRaw("INBOX", []byte(raw), []imap.Flag{imap.FlagSeen}, time.Now())
	m, err := p.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.From.Name != "José" || m.From.Email != "jose@qa.test" || len(m.To) != 2 || m.To[1].Name != "B, C" || len(m.Cc) != 1 {
		t.Errorf("addresses: %+v %+v %+v", m.From, m.To, m.Cc)
	}
	if m.Subject != "café" || !strings.Contains(m.BodyText, "café au lait") || !strings.Contains(m.BodyHTML, "café html") {
		t.Errorf("decoded: %q %q %q", m.Subject, m.BodyText, m.BodyHTML)
	}
	if m.RFCMessageID != "<m1@qa.test>" || m.References != "<root@qa.test> <mid@qa.test>" || m.Unread || m.HasAttachments || len(m.Attachments) != 0 {
		t.Errorf("headers: %+v", m)
	}
	if m.ThreadID != b64.EncodeToString([]byte("<root@qa.test>")) {
		t.Errorf("thread id %q is not the first Reference", m.ThreadID)
	}
	if !m.Date.Equal(time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("date = %v", m.Date)
	}
	if len(m.Mailboxes) != 1 || m.Mailboxes[0] != provider.MailboxInbox {
		t.Errorf("mailboxes = %v", m.Mailboxes)
	}
}

func TestBadIDsAreNotFound(t *testing.T) {
	p := newFixture(t).provider()
	for _, id := range []string{"", "a.b", "!!.1.1", b64.EncodeToString([]byte("INBOX")) + ".x.1", b64.EncodeToString([]byte("INBOX")) + ".1.0"} {
		if _, err := p.GetMessage(ctx, id); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("GetMessage(%q) err = %v", id, err)
		}
	}
	if _, err := p.GetMessage(ctx, messageID("NoSuchFolder", 1, 1)); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("unknown folder err = %v", err)
	}
	if _, err := p.GetMessage(ctx, messageID("INBOX", 1, 99)); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("unknown uid err = %v", err)
	}
	if _, err := p.GetThread(ctx, "not-a-thread"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("bad thread id err = %v", err)
	}
}

func TestAttachmentEncodings(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	raw := "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: att\r\nMessage-ID: <att@qa.test>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\nContent-Type: text/plain\r\n\r\nhi\r\n" +
		"--m\r\nContent-Type: text/csv; name=\"t.csv\"\r\nContent-Disposition: attachment; filename=\"t.csv\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\na=3Db,c\r\n" +
		"--m\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"raw.bin\"\r\n\r\nplain bytes\r\n--m--\r\n"
	id, _ := f.appendRaw("INBOX", []byte(raw), nil, time.Now())
	m, err := p.GetMessage(ctx, id)
	if err != nil || len(m.Attachments) != 2 || !m.HasAttachments {
		t.Fatalf("message = %+v, %v", m, err)
	}
	read := func(att string) (string, provider.AttachmentMeta) {
		rc, meta, err := p.OpenAttachment(ctx, id, att)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b), meta
	}
	if got, meta := read("2"); got != "a=b,c" || meta.Filename != "t.csv" || meta.MIMEType != "text/csv" {
		t.Errorf("qp attachment = %q %+v", got, meta)
	}
	if got, _ := read("3"); got != "plain bytes" {
		t.Errorf("raw attachment = %q", got)
	}
	for _, bad := range []string{"1", "9", "x", "", "0", "1.2.3"} {
		if _, _, err := p.OpenAttachment(ctx, id, bad); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("OpenAttachment(%q) err = %v, want ErrNotFound", bad, err)
		}
	}
}

func TestOversizeAttachmentIsTooLarge(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	big := strings.Repeat("A", provider.MaxAttachment*4/3+4096)
	raw := "From: a@qa.test\r\nTo: " + testUser + "\r\nSubject: big\r\nMessage-ID: <big@qa.test>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\nContent-Type: text/plain\r\n\r\nhi\r\n--m\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"big.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + big + "\r\n--m--\r\n"
	id, _ := f.appendRaw("INBOX", []byte(raw), nil, time.Now())
	if _, _, err := p.OpenAttachment(ctx, id, "2"); !errors.Is(err, provider.ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

func TestThreadAcrossInboxAndSent(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	mk := func(id, refs, subject string, d int) []byte {
		h := "From: a@qa.test\r\nTo: b@qa.test\r\nSubject: " + subject + "\r\nDate: " + time.Date(2026, 3, d, 9, 0, 0, 0, time.UTC).Format(time.RFC1123Z) + "\r\nMessage-ID: " + id + "\r\n"
		if refs != "" {
			h += "References: " + refs + "\r\nIn-Reply-To: " + refs[strings.LastIndex(refs, "<"):] + "\r\n"
		}
		return []byte(h + "\r\nbody\r\n")
	}
	f.appendRaw("INBOX", mk("<t1@qa.test>", "", "start", 1), []imap.Flag{imap.FlagSeen}, time.Now())
	f.appendRaw("Sent", mk("<t2@qa.test>", "<t1@qa.test>", "Re: start", 2), []imap.Flag{imap.FlagSeen}, time.Now())
	f.appendRaw("INBOX", mk("<t3@qa.test>", "<t1@qa.test> <t2@qa.test>", "Re: Re: start", 3), []imap.Flag{imap.FlagSeen}, time.Now())
	f.appendRaw("INBOX", mk("<other@qa.test>", "", "unrelated", 4), []imap.Flag{imap.FlagSeen}, time.Now())
	id := b64.EncodeToString([]byte("<t1@qa.test>"))
	th, err := p.GetThread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var subjects []string
	for _, m := range th.Messages {
		subjects = append(subjects, m.Subject)
		if m.BodyText == "" {
			t.Errorf("thread message %s has no body", m.ID)
		}
	}
	if th.ID != id || strings.Join(subjects, "|") != "start|Re: start|Re: Re: start" {
		t.Fatalf("thread = %v", subjects)
	}
	if _, err := p.GetThread(ctx, b64.EncodeToString([]byte("<none@qa.test>"))); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("missing thread err = %v", err)
	}
}

func TestListMailboxesRoles(t *testing.T) {
	p := newFixture(t).provider()
	boxes, err := p.ListMailboxes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]provider.Mailbox{}
	for _, b := range boxes {
		got[b.ID] = b
	}
	for _, id := range []string{provider.MailboxInbox, provider.MailboxSent, provider.MailboxDraft, provider.MailboxTrash} {
		if b, ok := got[id]; !ok || !b.System {
			t.Errorf("%s missing or not system: %+v", id, boxes)
		}
	}
	for name, want := range map[string]string{
		"Sent Items": provider.MailboxSent, "INBOX/Drafts": provider.MailboxDraft, "Deleted Items": provider.MailboxTrash, "Junk E-mail": provider.MailboxSpam, "Archive": "",
	} {
		if r := roleOf(&imap.ListData{Mailbox: name, Delim: '/'}); r != want {
			t.Errorf("roleOf(%q) = %q, want %q", name, r, want)
		}
	}
	if r := roleOf(&imap.ListData{Mailbox: "Stuff", Attrs: []imap.MailboxAttr{imap.MailboxAttrSent}}); r != provider.MailboxSent {
		t.Errorf("special-use \\Sent = %q", r)
	}
	if r := roleOf(&imap.ListData{Mailbox: "Sent", Attrs: []imap.MailboxAttr{imap.MailboxAttrNoSelect}}); r != "" {
		t.Errorf("\\Noselect mailbox got role %q", r)
	}
}

// ---- drafts ----

func draftsOf(t *testing.T, p *Provider) []provider.Message {
	t.Helper()
	res, err := p.Search(ctx, provider.Query{Mailbox: provider.MailboxDraft})
	if err != nil {
		t.Fatal(err)
	}
	return res.Messages
}

func TestUpdateDraftReplacesOld(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "v1", "first")})
	if err != nil {
		t.Fatal(err)
	}
	if got := draftsOf(t, p); len(got) != 1 || got[0].Subject != "v1" {
		t.Fatalf("after create: %+v", got)
	}
	if _, err := p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: approved(t, "v2", "second")}); err != nil {
		t.Fatal(err)
	}
	got := draftsOf(t, p)
	if len(got) != 1 || got[0].Subject != "v2" {
		t.Fatalf("after update the Drafts mailbox holds %+v, want exactly the new version", got)
	}
	if n := f.count("Drafts"); n != 1 {
		t.Fatalf("Drafts holds %d messages after expunge, want 1", n)
	}
	// Updating twice more never accumulates.
	for _, s := range []string{"v3", "v4"} {
		if _, err := p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: approved(t, s, "x")}); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count("Drafts"); n != 1 {
		t.Fatalf("Drafts holds %d messages after 3 updates", n)
	}
}

func TestUpdateDraftKeepsTokenID(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "v1", "first")})
	if err != nil {
		t.Fatal(err)
	}
	if !draftToken.MatchString(d.ID) {
		t.Fatalf("draft id %q is not a random token", d.ID)
	}
	up, err := p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: approved(t, "v2", "second")})
	if err != nil {
		t.Fatal(err)
	}
	if up.ID != d.ID {
		t.Fatalf("id changed from %q to %q", d.ID, up.ID)
	}
	if up.MessageID == d.MessageID {
		t.Fatalf("the message id %q did not move with the new UID", up.MessageID)
	}
	// The stored message carries \Draft and the keyword; the message itself has
	// no moose header.
	c := f.client()
	if _, err := c.Select("Drafts", &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		t.Fatal(err)
	}
	var set imap.UIDSet
	set.AddRange(1, 0)
	bufs, err := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil || len(bufs) != 1 {
		t.Fatalf("fetch = %v, %v", bufs, err)
	}
	if !hasFlag(bufs[0].Flags, imap.Flag("$moose-d-"+d.ID)) || !hasFlag(bufs[0].Flags, imap.FlagDraft) {
		t.Errorf("flags = %v", bufs[0].Flags)
	}
	if bytes.Contains(bytes.ToLower(bufs[0].BodySection[0].Bytes), []byte("moose")) {
		t.Errorf("a header was added to the draft:\n%s", bufs[0].BodySection[0].Bytes)
	}
	got, err := p.GetDraftRaw(ctx, d.ID)
	if err != nil || !bytes.Equal(got, approved(t, "v2", "second")) {
		t.Fatalf("GetDraftRaw = %q, %v", got, err)
	}
}

func TestDraftsUnsupportedWithoutKeywords(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.noKeywords = true })
	p := f.provider()
	_, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "v1", "x")})
	if !errors.Is(err, provider.ErrUnsupported) || !strings.Contains(err.Error(), "keyword") {
		t.Fatalf("err = %v, want ErrUnsupported naming keywords", err)
	}
	if n := f.count("Drafts"); n != 0 {
		t.Fatalf("a refused draft left %d messages behind", n)
	}
	for name, err := range map[string]error{
		"update": func() error {
			_, e := p.UpdateDraft(ctx, strings.Repeat("a", 32), provider.DraftInput{Raw: approved(t, "v", "x")})
			return e
		}(),
		"get":    func() error { _, e := p.GetDraftRaw(ctx, strings.Repeat("a", 32)); return e }(),
		"delete": func() error { return p.DeleteDraft(ctx, strings.Repeat("a", 32)) }(),
	} {
		if !errors.Is(err, provider.ErrUnsupported) || !strings.Contains(err.Error(), "keyword") {
			t.Errorf("%s err = %v, want ErrUnsupported naming keywords", name, err)
		}
	}
}

func TestDraftsNeedUIDPlusOrMove(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.noUIDPlus, o.noMove = true, true })
	p := f.provider()
	d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "v1", "x")})
	if err != nil {
		t.Fatalf("create needs neither extension: %v", err)
	}
	_, err = p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: approved(t, "v2", "y")})
	if !errors.Is(err, provider.ErrUnsupported) || !strings.Contains(err.Error(), "UIDPLUS") || !strings.Contains(err.Error(), "MOVE") {
		t.Fatalf("update err = %v, want ErrUnsupported naming UIDPLUS and MOVE", err)
	}
	if n := f.count("Drafts"); n != 1 {
		t.Fatalf("a refused update changed Drafts to %d messages", n)
	}
	if err := p.DeleteDraft(ctx, d.ID); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("delete err = %v", err)
	}
}

func TestUpdateDraftWithoutUIDPlusUsesMove(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.noUIDPlus = true })
	p := f.provider()
	d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "v1", "first")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(d.MessageID, ".1") {
		t.Fatalf("create without APPENDUID got message id %q, want UID 1 found by keyword", d.MessageID)
	}
	up, err := p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: approved(t, "v2", "second")})
	if err != nil {
		t.Fatal(err)
	}
	if up.ID != d.ID || !strings.HasSuffix(up.MessageID, ".2") {
		t.Fatalf("update = %+v, want same id and the new UID 2", up)
	}
	if got := draftsOf(t, p); len(got) != 1 || got[0].Subject != "v2" {
		t.Fatalf("Drafts holds %+v, want exactly v2", got)
	}
	if n := f.count("Moose/Retired"); n != 0 {
		t.Fatalf("Moose/Retired holds %d messages, want it expunged", n)
	}
	wire := f.imapWire.String()
	if !strings.Contains(wire, "UID MOVE") {
		t.Errorf("the update never used UID MOVE")
	}
	if strings.Contains(wire, "UID EXPUNGE") {
		t.Errorf("the no-UIDPLUS path sent UID EXPUNGE")
	}
	if got, err := p.GetDraftRaw(ctx, d.ID); err != nil || !bytes.Equal(got, approved(t, "v2", "second")) {
		t.Fatalf("GetDraftRaw = %q, %v", got, err)
	}
	if err := p.DeleteDraft(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if n := f.count("Drafts"); n != 0 {
		t.Fatalf("Drafts holds %d after delete", n)
	}
}

func TestUpdateDraftLeavesOtherDeletedDrafts(t *testing.T) {
	for name, opt := range map[string]func(*fixtureOpts){
		"uidplus":   func(*fixtureOpts) {},
		"move-only": func(o *fixtureOpts) { o.noUIDPlus = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, opt)
			p := f.provider()
			other := approved(t, "someone else", "kept")
			_, data := f.appendRaw("Drafts", other, []imap.Flag{imap.FlagDraft, imap.FlagDeleted}, time.Now())
			d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "v1", "first")})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: approved(t, "v2", "second")}); err != nil {
				t.Fatal(err)
			}
			if err := p.DeleteDraft(ctx, d.ID); err != nil {
				t.Fatal(err)
			}
			if n := f.count("Drafts"); n != 1 {
				t.Fatalf("Drafts holds %d, want only the other client's \\Deleted draft", n)
			}
			c := f.client()
			if _, err := c.Select("Drafts", &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
				t.Fatal(err)
			}
			var set imap.UIDSet
			set.AddNum(data.UID)
			got, err := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true}).Collect()
			if err != nil || len(got) != 1 || !hasFlag(got[0].Flags, imap.FlagDeleted) {
				t.Fatalf("the other draft is gone or lost its flag: %v, %v", got, err)
			}
		})
	}
}

func TestDraftSizeLimits(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	huge := []byte("From: a@qa.test\r\nTo: b@qa.test\r\nSubject: huge\r\n\r\n" + strings.Repeat("x", provider.MaxDraftRaw))
	if _, err := p.CreateDraft(ctx, provider.DraftInput{Raw: huge}); !errors.Is(err, provider.ErrDraftTooLarge) {
		t.Fatalf("oversize create err = %v", err)
	}
	// A draft that was stored by another client and is over the limit is not read.
	token := strings.Repeat("b", 32)
	f.appendRaw("Drafts", huge, []imap.Flag{imap.FlagDraft, imap.Flag("$moose-d-" + token)}, time.Now())
	if _, err := p.GetDraftRaw(ctx, token); !errors.Is(err, provider.ErrDraftTooLarge) {
		t.Fatalf("oversize read err = %v", err)
	}
	if _, err := p.UpdateDraft(ctx, token, provider.DraftInput{Raw: huge}); !errors.Is(err, provider.ErrDraftTooLarge) {
		t.Fatalf("oversize update err = %v", err)
	}
	if err := p.DeleteDraft(ctx, token); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := p.DeleteDraft(ctx, token); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("second delete err = %v", err)
	}
}

func TestDraftsMailboxCreatedWhenMissing(t *testing.T) {
	f := newFixture(t)
	p := f.provider()
	if err := f.user.Delete("Drafts"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.GetDraftRaw(ctx, strings.Repeat("c", 32)); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("read without a Drafts mailbox err = %v", err)
	}
	if _, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "v1", "x")}); err != nil {
		t.Fatal(err)
	}
	if n := f.count("Drafts"); n != 1 {
		t.Fatalf("Drafts holds %d", n)
	}
}

func TestCanceledContext(t *testing.T) {
	p := newFixture(t).provider()
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.ListMailboxes(cctx); err == nil {
		t.Fatal("a cancelled context succeeded")
	}
	if _, err := p.SendDraft(cctx, approved(t, "s", "b"), ""); err == nil {
		t.Fatal("a cancelled context sent")
	}
}
