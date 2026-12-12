package smtpimap

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/mail"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
)

var imapBoxFor = map[string]string{
	provider.MailboxInbox: "INBOX", provider.MailboxSent: "Sent", provider.MailboxDraft: "Drafts", provider.MailboxTrash: "Trash",
}

// seeder arranges the in-process servers for the conformance suites.
type seeder struct {
	f *fixture
	p *recordingProvider

	n     int
	roots map[string]string // thread key -> root Message-ID
}

// recordingProvider remembers what SendDraft was given, so Delivered can speak
// for the sender's view of the message (see Delivered).
type recordingProvider struct {
	*Provider
	mu       sync.Mutex
	approved [][]byte
}

func (r *recordingProvider) SendDraft(ctx context.Context, raw []byte, threadID string) (provider.SentMessage, error) {
	r.mu.Lock()
	r.approved = append(r.approved, append([]byte(nil), raw...))
	r.mu.Unlock()
	return r.Provider.SendDraft(ctx, raw, threadID)
}

func (s *seeder) SeedMessage(t *testing.T, m providertest.SeedMessage) providertest.Seeded {
	t.Helper()
	s.n++
	msgID := fmt.Sprintf("<seed-%d@example.test>", s.n)
	refs := ""
	threadRoot := msgID
	if m.ThreadKey != "" {
		if root, ok := s.roots[m.ThreadKey]; ok {
			threadRoot, refs = root, root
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
		t.Fatalf("seeder: unknown mailbox %q", m.Mailbox)
	}
	id, _ := s.f.appendRaw(box, raw, flags, m.Date)
	return providertest.Seeded{ID: id, ThreadID: b64.EncodeToString([]byte(threadRoot)), AttachmentID: attID}
}

func seedRaw(m providertest.SeedMessage, msgID, refs string) ([]byte, string) {
	var b bytes.Buffer
	to := make([]string, len(m.To))
	for i, a := range m.To {
		to[i] = (&mail.Address{Name: a.Name, Address: a.Email}).String()
	}
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: %s\r\n",
		(&mail.Address{Name: m.From.Name, Address: m.From.Email}).String(), strings.Join(to, ", "), m.Subject, m.Date.Format(time.RFC1123Z), msgID)
	if refs != "" {
		fmt.Fprintf(&b, "In-Reply-To: %s\r\nReferences: %s\r\n", refs, refs)
	}
	b.WriteString("MIME-Version: 1.0\r\n")
	if m.Attachment == nil {
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n" + m.Body + "\r\n")
		return b.Bytes(), ""
	}
	enc := base64.StdEncoding.EncodeToString(m.Attachment.Data)
	var wrapped strings.Builder
	for len(enc) > 76 {
		wrapped.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	wrapped.WriteString(enc + "\r\n")
	fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=bnd\r\n\r\n--bnd\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n"+
		"--bnd\r\nContent-Type: %s; name=%q\r\nContent-Disposition: attachment; filename=%q\r\nContent-Transfer-Encoding: base64\r\n\r\n%s--bnd--\r\n",
		m.Body, m.Attachment.MIMEType, m.Attachment.Filename, m.Attachment.Filename, wrapped.String())
	return b.Bytes(), "2"
}

func (s *seeder) Fail(t *testing.T, f providertest.Failure) { s.f.setMode(f) }

var bccLine = regexp.MustCompile(`(?mi)^Bcc:[^\r\n]*\r\n(?:[ \t][^\r\n]*\r\n)*`)

// Delivered returns the approved bytes of each message the SMTP server took,
// but only when the server received exactly those bytes minus the Bcc header
// and an envelope that names every To, Cc and Bcc recipient. That is the
// Bcc contract: the sender's copy has the Bcc header, what travels does not,
// and the Bcc recipient is still in the envelope. A message that does not
// meet it is returned as the server saw it, so the suite then fails on it.
func (s *seeder) Delivered(t *testing.T) [][]byte {
	t.Helper()
	got := s.f.deliveries()
	s.p.mu.Lock()
	approved := append([][]byte(nil), s.p.approved...)
	s.p.mu.Unlock()
	var out [][]byte
	for i, d := range got {
		if i < len(approved) && bytes.Equal(d.data, bccLine.ReplaceAll(approved[i], nil)) && sameRcpts(d.rcpts, approved[i]) && d.from == testUser {
			out = append(out, approved[i])
			continue
		}
		out = append(out, d.data)
	}
	return out
}

func sameRcpts(env []string, approved []byte) bool {
	msg, err := mail.ReadMessage(bytes.NewReader(approved))
	if err != nil {
		return false
	}
	var want []string
	for _, h := range []string{"To", "Cc", "Bcc"} {
		list, _ := msg.Header.AddressList(h)
		for _, a := range list {
			want = append(want, strings.ToLower(a.Address))
		}
	}
	var have []string
	for _, e := range env {
		have = append(have, strings.ToLower(e))
	}
	sort.Strings(want)
	sort.Strings(have)
	return strings.Join(want, ",") == strings.Join(have, ",")
}

func conformanceFactory(t *testing.T) (provider.Provider, providertest.Seeder) {
	f := newFixture(t)
	rp := &recordingProvider{Provider: f.provider()}
	return rp, &seeder{f: f, p: rp, roots: map[string]string{}}
}

func TestConformance(t *testing.T) {
	t.Run("Read", func(t *testing.T) { providertest.RunRead(t, conformanceFactory) })
	t.Run("Draft", func(t *testing.T) { providertest.RunDraft(t, conformanceFactory) })
	t.Run("Send", func(t *testing.T) { providertest.RunSend(t, conformanceFactory) })
}
