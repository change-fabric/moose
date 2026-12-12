//go:build qamail

// Integration against the QA mail stack (deploy/qa-mail, stock Maddy): the
// conformance suites, plus the round trip between alice and bob. Run with
// `make qa-mail-test`. The environment is the one test/qamail uses:
// MOOSE_QAMAIL_ADDR (default maddy), MOOSE_QAMAIL_CA and the two passwords.
//
// Two things a real server does that the in-process one does not shape this
// file. Maddy accepts only alice@qa.test and bob@qa.test, so the suites'
// example.com addresses are translated to those before they reach the
// provider. And a real MTA adds Received and other headers, so "delivered" is
// proved two ways instead of by byte comparison with the recipient's copy:
// the sender's Sent copy must be exactly the bytes handed to SendDraft, and
// the recipient's copy must carry the same From, To, Cc, Subject and body.
package smtpimap

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
)

const (
	qaAlice = "alice@qa.test"
	qaBob   = "bob@qa.test"
)

func qaHost() string {
	if h := os.Getenv("MOOSE_QAMAIL_ADDR"); h != "" {
		return h
	}
	return "maddy"
}

func qaRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

func qaPool(t *testing.T) *x509.CertPool {
	t.Helper()
	path := os.Getenv("MOOSE_QAMAIL_CA")
	if path == "" {
		t.Fatal("MOOSE_QAMAIL_CA is not set")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(qaRoot(t), path)
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read CA: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("CA file has no certificates")
	}
	return pool
}

func qaPassword(t *testing.T, user string) string {
	t.Helper()
	key := "MOOSE_QAMAIL_ALICE_PASSWORD"
	if user == qaBob {
		key = "MOOSE_QAMAIL_BOB_PASSWORD"
	}
	p := os.Getenv(key)
	if p == "" {
		t.Fatalf("%s is not set", key)
	}
	return p
}

func qaConfig(t *testing.T, user, password string) Config {
	return Config{
		SMTPHost: qaHost(), SMTPPort: 587, IMAPHost: qaHost(), IMAPPort: 993,
		Username: user, Password: password, Address: user, RootCAs: qaPool(t), AccountID: user,
	}
}

func qaProvider(t *testing.T, user string) *Provider {
	t.Helper()
	p, err := New(qaConfig(t, user, qaPassword(t, user)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// qaClient is a plain IMAP client for seeding, wiping and inspecting.
func qaClient(t *testing.T, user string) *imapclient.Client {
	t.Helper()
	c, err := imapclient.DialTLS(fmt.Sprintf("%s:993", qaHost()), &imapclient.Options{TLSConfig: qaProvider(t, user).tlsConfig(qaHost())})
	if err != nil {
		t.Fatalf("imaps dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Login(user, qaPassword(t, user)).Wait(); err != nil {
		t.Fatalf("imap login %s: %v", user, err)
	}
	return c
}

// qaReset empties every mailbox of user and makes sure Sent, Drafts and Trash
// exist, so each test starts from the same state on a stack that keeps data.
func qaReset(t *testing.T, user string) {
	t.Helper()
	c := qaClient(t, user)
	list, err := c.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, ld := range list {
		have[strings.ToLower(ld.Mailbox)] = true
	}
	for _, name := range []string{"Sent", "Drafts", "Trash"} {
		if !have[strings.ToLower(name)] {
			if err := c.Create(name, nil).Wait(); err != nil {
				t.Fatalf("create %s: %v", name, err)
			}
		}
	}
	list, err = c.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	for _, ld := range list {
		skip := false
		for _, a := range ld.Attrs {
			skip = skip || a == imap.MailboxAttrNoSelect
		}
		if skip {
			continue
		}
		sd, err := c.Select(ld.Mailbox, nil).Wait()
		if err != nil {
			t.Fatalf("select %s: %v", ld.Mailbox, err)
		}
		if sd.NumMessages == 0 {
			continue
		}
		var all imap.SeqSet
		all.AddRange(1, 0)
		if err := c.Store(all, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
			t.Fatalf("flag %s: %v", ld.Mailbox, err)
		}
		if err := c.Expunge().Close(); err != nil {
			t.Fatalf("expunge %s: %v", ld.Mailbox, err)
		}
	}
}

// qaTranslate maps the suites' example.com addresses onto the two accounts.
var qaTranslate = strings.NewReplacer(
	"me@example.com", qaAlice, "you@example.com", qaBob, "cc@example.com", qaAlice, "bcc@example.com", qaBob,
)

type qaSent struct {
	original, translated []byte
	err                  error
}

// qaSeeder runs the suites with bob as the account under test and alice as the
// sender the suites' messages are submitted as.
type qaSeeder struct {
	t       *testing.T
	bob     *Provider
	mu      sync.Mutex
	sent    []qaSent
	refuse  bool // send to addresses Maddy refuses
	badAuth bool
	n       int
	roots   map[string]string
	alice   *Provider
}

// qaProviderUnderTest is what the suites drive: reads and drafts go to bob,
// SendDraft goes out as alice.
type qaProviderUnderTest struct {
	*Provider
	s *qaSeeder
}

func (p *qaProviderUnderTest) SendDraft(ctx context.Context, raw []byte, threadID string) (provider.SentMessage, error) {
	p.s.mu.Lock()
	sender := p.s.alice
	translated := raw
	if !p.s.refuse {
		translated = []byte(qaTranslate.Replace(string(raw)))
	}
	p.s.mu.Unlock()
	sent, err := sender.SendDraft(ctx, translated, threadID)
	p.s.mu.Lock()
	p.s.sent = append(p.s.sent, qaSent{original: append([]byte(nil), raw...), translated: translated, err: err})
	p.s.mu.Unlock()
	return sent, err
}

func qaFactory(t *testing.T) (provider.Provider, providertest.Seeder) {
	t.Helper()
	qaReset(t, qaBob)
	qaReset(t, qaAlice)
	s := &qaSeeder{t: t, bob: qaProvider(t, qaBob), alice: qaProvider(t, qaAlice), roots: map[string]string{}}
	return &qaProviderUnderTest{Provider: s.bob, s: s}, s
}

func (s *qaSeeder) SeedMessage(t *testing.T, m providertest.SeedMessage) providertest.Seeded {
	t.Helper()
	s.n++
	msgID := fmt.Sprintf("<seed-%d-%d@example.test>", time.Now().UnixNano(), s.n)
	refs, root := "", msgID
	if m.ThreadKey != "" {
		if r, ok := s.roots[m.ThreadKey]; ok {
			refs, root = r, r
		} else {
			s.roots[m.ThreadKey] = msgID
		}
	}
	raw, attID := seedRaw(m, msgID, refs)
	var flags []imap.Flag
	if !m.Unread {
		flags = append(flags, imap.FlagSeen)
	}
	box, ok := imapBoxFor[m.Mailbox]
	if !ok {
		t.Fatalf("unknown mailbox %q", m.Mailbox)
	}
	c := qaClient(t, qaBob)
	cmd := c.Append(box, int64(len(raw)), &imap.AppendOptions{Flags: flags, Time: m.Date})
	if _, err := cmd.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.Wait(); err != nil {
		t.Fatalf("append: %v", err)
	}
	// Maddy does not advertise UIDPLUS, so APPEND answers no APPENDUID: the
	// new message is the highest UID in the mailbox.
	sd, err := c.Select(box, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		t.Fatal(err)
	}
	found, err := c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
	if err != nil || len(found.AllUIDs()) == 0 {
		t.Fatalf("uid search after append: %v", err)
	}
	uids := found.AllUIDs()
	data := &imap.AppendData{UIDValidity: sd.UIDValidity, UID: uids[len(uids)-1]}
	return providertest.Seeded{ID: messageID(box, data.UIDValidity, data.UID), ThreadID: b64.EncodeToString([]byte(root)), AttachmentID: attID}
}

func (s *qaSeeder) Fail(t *testing.T, f providertest.Failure) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch f {
	case providertest.FailNone:
		s.refuse, s.badAuth = false, false
	case providertest.FailSendRejected:
		s.refuse = true // you@example.com is not a QA recipient: Maddy answers 550 5.7.1
	case providertest.FailAuth:
		cfg := qaConfig(t, qaBob, "not-the-password")
		bad, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s.bob.cfg = bad.cfg
		cfgA := qaConfig(t, qaAlice, "not-the-password")
		s.alice, _ = New(cfgA)
	case providertest.FailRateLimit:
		t.Skip("stock Maddy cannot be made to rate limit on demand; the in-process suite covers it")
	case providertest.FailSendResponseLost:
		t.Skip("a lost DATA reply cannot be induced on stock Maddy; the in-process suite covers it")
	}
}

// Delivered returns the suite's own bytes for every send that succeeded, once
// both halves of "delivered" hold: alice's Sent copy is exactly what SendDraft
// was given, and bob's INBOX carries a message with the same fields.
func (s *qaSeeder) Delivered(t *testing.T) [][]byte {
	t.Helper()
	s.mu.Lock()
	sent := append([]qaSent(nil), s.sent...)
	s.mu.Unlock()
	var out [][]byte
	for _, m := range sent {
		if m.err != nil {
			continue
		}
		sentCopy := qaFetchAll(t, qaAlice, "Sent")
		if len(sentCopy) == 0 || !bytes.Equal(sentCopy[len(sentCopy)-1], m.translated) {
			out = append(out, []byte("Sent copy is not the approved bytes"))
			continue
		}
		var inbox [][]byte
		deadline := time.Now().Add(30 * time.Second)
		for {
			inbox = qaFetchAll(t, qaBob, "INBOX")
			if len(inbox) > 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if len(inbox) == 0 {
			out = append(out, []byte("nothing reached bob's INBOX"))
			continue
		}
		want, err1 := providertest.ParseFields(m.translated)
		got, err2 := providertest.ParseFields(inbox[len(inbox)-1])
		want.Bcc = nil // the recipient never sees the Bcc header
		if err1 != nil || err2 != nil || providertest.SameFields(want, got) != "" {
			out = append(out, []byte(fmt.Sprintf("recipient copy differs: %v %v %s", err1, err2, providertest.SameFields(want, got))))
			continue
		}
		out = append(out, m.original)
	}
	return out
}

// qaFetchAll returns the raw bytes of every message in a mailbox, oldest first.
func qaFetchAll(t *testing.T, user, mailbox string) [][]byte {
	t.Helper()
	c := qaClient(t, user)
	sd, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		t.Fatalf("select %s/%s: %v", user, mailbox, err)
	}
	if sd.NumMessages == 0 {
		return nil
	}
	var all imap.SeqSet
	all.AddRange(1, 0)
	bufs, err := c.Fetch(all, &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, b := range bufs {
		out = append(out, b.BodySection[0].Bytes)
	}
	return out
}

func TestQAMailConformance(t *testing.T) {
	t.Run("Read", func(t *testing.T) { providertest.RunRead(t, qaFactory) })
	t.Run("Draft", func(t *testing.T) { providertest.RunDraft(t, qaFactory) })
	t.Run("Send", func(t *testing.T) { providertest.RunSend(t, qaFactory) })
}

// TestQAMailDraftKeywordSurvivesUpdate checks Maddy keeps the $moose-d-
// keyword on the message an update stores, and leaves exactly one message.
func TestQAMailDraftKeywordSurvivesUpdate(t *testing.T) {
	qaReset(t, qaBob)
	p := qaProvider(t, qaBob)
	ctx := context.Background()
	d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: approved(t, "keyword v1", "one")})
	if err != nil {
		t.Fatalf("CreateDraft on Maddy: %v", err)
	}
	if _, err := p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: approved(t, "keyword v2", "two")}); err != nil {
		t.Fatalf("UpdateDraft on Maddy: %v", err)
	}
	c := qaClient(t, qaBob)
	if _, err := c.Select("Drafts", &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		t.Fatal(err)
	}
	var all imap.SeqSet
	all.AddRange(1, 0)
	bufs, err := c.Fetch(all, &imap.FetchOptions{UID: true, Flags: true}).Collect()
	if err != nil || len(bufs) != 1 {
		t.Fatalf("Drafts holds %d messages after an update, want 1 (%v)", len(bufs), err)
	}
	if !hasFlag(bufs[0].Flags, imap.Flag("$moose-d-"+d.ID)) || !hasFlag(bufs[0].Flags, imap.FlagDraft) {
		t.Fatalf("Maddy kept flags %v, want \\Draft and $moose-d-%s", bufs[0].Flags, d.ID)
	}
	raw, err := p.GetDraftRaw(ctx, d.ID)
	if err != nil || !bytes.Equal(raw, approved(t, "keyword v2", "two")) {
		t.Fatalf("GetDraftRaw = %q, %v", raw, err)
	}
	if err := p.DeleteDraft(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
}

// qaMessage builds a multipart message with one attachment.
func qaMessage(from, to, subject, body string, attachment []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(attachment)
	var wrapped strings.Builder
	for len(enc) > 76 {
		wrapped.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	wrapped.WriteString(enc + "\r\n")
	return []byte(fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <rt-%d@qa.test>\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: multipart/mixed; boundary=rt\r\n\r\n--rt\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n"+
		"--rt\r\nContent-Type: application/octet-stream; name=\"data.bin\"\r\nContent-Disposition: attachment; filename=\"data.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\n%s--rt--\r\n",
		from, to, subject, time.Now().Format(time.RFC1123Z), time.Now().UnixNano(), body, wrapped.String()))
}

func TestQAMailRoundTrip(t *testing.T) {
	qaReset(t, qaAlice)
	qaReset(t, qaBob)
	ctx := context.Background()
	for _, dir := range []struct{ from, to string }{{qaAlice, qaBob}, {qaBob, qaAlice}} {
		sender, reader := qaProvider(t, dir.from), qaProvider(t, dir.to)
		subject := fmt.Sprintf("roundtrip %s to %s %d", dir.from, dir.to, time.Now().UnixNano())
		payload := bytes.Repeat([]byte{0, 1, 2, 254, 255, '\r', '\n'}, 300)
		sent, err := sender.SendDraft(ctx, qaMessage(dir.from, dir.to, subject, "round trip body", payload), "")
		if err != nil {
			t.Fatalf("%s -> %s: %v", dir.from, dir.to, err)
		}
		if sent.MessageID == "" {
			t.Fatal("no message id")
		}
		var got provider.Message
		deadline := time.Now().Add(30 * time.Second)
		for {
			res, err := reader.Search(ctx, provider.Query{Subject: subject})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Messages) == 1 {
				if got, err = reader.GetMessage(ctx, res.Messages[0].ID); err != nil {
					t.Fatal(err)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%q never reached %s within 30s", subject, dir.to)
			}
			time.Sleep(250 * time.Millisecond)
		}
		if !strings.Contains(got.BodyText, "round trip body") || got.From.Email != dir.from || !got.Unread {
			t.Errorf("message = %+v", got)
		}
		if len(got.Attachments) != 1 || got.Attachments[0].Filename != "data.bin" {
			t.Fatalf("attachments = %+v", got.Attachments)
		}
		rc, _, err := reader.OpenAttachment(ctx, got.ID, got.Attachments[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		data := new(bytes.Buffer)
		_, _ = data.ReadFrom(rc)
		rc.Close()
		if !bytes.Equal(data.Bytes(), payload) {
			t.Errorf("attachment bytes differ: got %d, want %d", data.Len(), len(payload))
		}
		// Reading did not mark it seen, and the sender's Sent copy exists.
		if again, _ := reader.GetMessage(ctx, got.ID); !again.Unread {
			t.Error("GetMessage set \\Seen on Maddy")
		}
		if box, err := sender.Search(ctx, provider.Query{Mailbox: provider.MailboxSent, Subject: subject}); err != nil || len(box.Messages) != 1 {
			t.Errorf("sender's Sent = %+v, %v", box, err)
		}
	}
}
