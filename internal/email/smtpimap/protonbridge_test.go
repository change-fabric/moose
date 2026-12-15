//go:build protonbridge

// Acceptance harness for a real Proton Mail Bridge on loopback. Run with
// `scripts/proton-env-run make proton-bridge-test`; the record is
// docs/acceptance/proton-bridge.md. Not part of CI: it needs a running Bridge
// and the account's values.
//
// The ten values are PROTON_BRIDGE_{IMAP,SMTP}_{HOST,PORT,USERNAME,PASSWORD,
// SECURITY}, plus an optional PROTON_BRIDGE_CERT_SHA256 the captured pin must
// equal. Each is read as MOOSE_PROTON_BRIDGE_<name> first (the Go container
// script forwards only MOOSE_ variables), then as PROTON_BRIDGE_<name>.
// MOOSE_PROTON_BRIDGE_DIAL_HOST, when set, replaces the host in every TCP dial
// (a container reaches the host's Bridge as host.docker.internal) while TLS
// still names the configured host; the pin, not the name, is what is trusted.
//
// Nothing here prints a credential, an address, a subject or a body: the log
// carries counts, booleans and mailbox names only. It writes one draft (deleted
// at the end). Steps 1 to 8 never submit to SMTP: step 8 runs the send engine
// with live sending off. Step 9 sends one real message over Bridge SMTP, and
// only when PROTON_BRIDGE_REAL_SEND_TO is set; otherwise it is skipped.
package smtpimap_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/sendflow/flowtest"
	. "github.com/change-fabric/moose/internal/email/smtpimap"
)

func pbEnv(name string) string {
	if v := os.Getenv("MOOSE_PROTON_BRIDGE_" + name); v != "" {
		return v
	}
	return os.Getenv("PROTON_BRIDGE_" + name)
}

func pbPort(t *testing.T, name string) int {
	t.Helper()
	n, err := strconv.Atoi(pbEnv(name))
	if err != nil {
		t.Fatalf("PROTON_BRIDGE_%s is not a number", name)
	}
	return n
}

// pbConfig is the account as the Bridge values describe it, unpinned.
func pbConfig(t *testing.T) Config {
	t.Helper()
	if pbEnv("IMAP_HOST") == "" || pbEnv("IMAP_PASSWORD") == "" {
		t.Skip("PROTON_BRIDGE_* is not set; run through scripts/proton-env-run")
	}
	cfg := Config{
		IMAPHost: pbEnv("IMAP_HOST"), IMAPPort: pbPort(t, "IMAP_PORT"), IMAPSecurity: strings.ToLower(pbEnv("IMAP_SECURITY")),
		SMTPHost: pbEnv("SMTP_HOST"), SMTPPort: pbPort(t, "SMTP_PORT"), SMTPSecurity: strings.ToLower(pbEnv("SMTP_SECURITY")),
		Username: pbEnv("IMAP_USERNAME"), Password: pbEnv("IMAP_PASSWORD"), Address: pbEnv("IMAP_USERNAME"),
		AccountID: "proton-bridge-acceptance",
	}
	if pbEnv("SMTP_USERNAME") != "" && pbEnv("SMTP_USERNAME") != cfg.Username || pbEnv("SMTP_PASSWORD") != "" && pbEnv("SMTP_PASSWORD") != cfg.Password {
		t.Fatal("Bridge issues one login for IMAP and SMTP, but the SMTP login differs from the IMAP one")
	}
	if h := pbEnv("DIAL_HOST"); h != "" {
		d := &net.Dialer{Timeout: 15 * time.Second}
		cfg.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return d.DialContext(ctx, network, net.JoinHostPort(h, port))
		}
	}
	return cfg
}

// pbClient is a plain IMAP client trusting only the pinned leaf, for inspection.
func pbClient(t *testing.T, cfg Config) *imapclient.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	dial := cfg.Dialer
	if dial == nil {
		d := &net.Dialer{Timeout: 15 * time.Second}
		dial = d.DialContext
	}
	conn, err := dial(ctx, "tcp", net.JoinHostPort(cfg.IMAPHost, strconv.Itoa(cfg.IMAPPort)))
	if err != nil {
		t.Fatal(err)
	}
	tc := &tls.Config{ServerName: cfg.IMAPHost, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || Fingerprint(raw[0]) != cfg.CertSHA256 {
				return ErrCertificateChanged
			}
			return nil
		}}
	var c *imapclient.Client
	if cfg.IMAPSecurity == SecuritySSL {
		c = imapclient.New(tls.Client(conn, tc), nil)
	} else {
		c, err = imapclient.NewStartTLS(conn, &imapclient.Options{TLSConfig: tc})
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Login(cfg.Username, cfg.Password).Wait(); err != nil {
		t.Fatalf("login: %v", err)
	}
	return c
}

func TestProtonBridge(t *testing.T) {
	cfg := pbConfig(t)
	ctx := context.Background()

	// Step 1: the certificate pin is captured without logging in.
	var pinned *Provider
	var pinnedCfg Config
	t.Run("1_pin_capture", func(t *testing.T) {
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		fp, err := Probe(pctx, cfg)
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if len(fp) != 64 {
			t.Fatalf("fingerprint is %d characters, want 64 hex", len(fp))
		}
		if want := pbEnv("CERT_SHA256"); want != "" {
			if strings.ToLower(strings.ReplaceAll(want, ":", "")) != fp {
				t.Fatal("captured pin does not equal PROTON_BRIDGE_CERT_SHA256")
			}
			t.Log("captured pin equals the one in the env file: true")
		}
		t.Logf("captured a 64 character SHA-256 pin (value withheld); imap security %q", cfg.IMAPSecurity)
		cfg.CertSHA256 = fp
		pinnedCfg = cfg
		if pinned, err = New(cfg); err != nil {
			t.Fatal(err)
		}
	})
	if pinned == nil {
		t.Fatal("no pin, nothing further can be proved")
	}
	p := pinned

	// Step 2: STARTTLS (or the configured security) on both protocols, with the
	// pin; and a wrong pin is refused.
	t.Run("2_tls_both_protocols", func(t *testing.T) {
		vctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := p.Verify(vctx); err != nil {
			t.Fatalf("Verify (SMTP AUTH then IMAP LOGIN) with the pin: %v", err)
		}
		t.Logf("smtp %s and imap %s verified with the pin", cfg.SMTPSecurity, cfg.IMAPSecurity)
		bad := cfg
		bad.CertSHA256 = strings.Repeat("0", 64)
		bp, err := New(bad)
		if err != nil {
			t.Fatal(err)
		}
		if err := bp.Verify(vctx); err == nil || !errors.Is(err, ErrCertificateChanged) {
			t.Fatalf("a wrong pin must fail with ErrCertificateChanged, got %v", err)
		}
		t.Log("a wrong pin is refused with certificate_changed: true")
	})

	// Step 3: list mailboxes.
	t.Run("3_list", func(t *testing.T) {
		boxes, err := p.ListMailboxes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(boxes))
		for _, b := range boxes {
			names = append(names, b.Name)
		}
		t.Logf("%d mailboxes: %s", len(boxes), strings.Join(names, ", "))
		if len(boxes) == 0 {
			t.Fatal("no mailboxes")
		}
	})

	// Steps 4 to 6 read what is already in the account.
	var first provider.Message
	t.Run("4_search", func(t *testing.T) {
		res, err := p.Search(ctx, provider.Query{Mailbox: provider.MailboxInbox, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("INBOX page: %d messages", len(res.Messages))
		if len(res.Messages) == 0 {
			t.Skip("INBOX is empty; nothing to search or fetch")
		}
		// The newest message can change between runs and a subject can repeat,
		// so build the query from the first message that has a subject and
		// accept any hit that carries that same subject.
		for _, m := range res.Messages {
			if first.ID == "" || (first.Subject == "" && m.Subject != "") {
				first = m
			}
		}
		if first.Subject != "" {
			byText, err := p.Search(ctx, provider.Query{Mailbox: provider.MailboxInbox, Subject: first.Subject, Limit: 25})
			if err != nil {
				t.Fatalf("search by subject: %v", err)
			}
			// Every hit must carry the subject (IMAP SUBJECT matches substrings), so a
			// Search that ignored the subject would fail here.
			want := strings.ToLower(first.Subject)
			allHaveSubject := len(byText.Messages) > 0
			for _, m := range byText.Messages {
				allHaveSubject = allHaveSubject && strings.Contains(strings.ToLower(m.Subject), want)
			}
			t.Logf("every subject-search hit carries the subject: %v (%d hits)", allHaveSubject, len(byText.Messages))
			if !allHaveSubject {
				t.Error("a subject search returned no hits, or a hit without the subject it was built from")
			}
		}
	})

	t.Run("5_fetch", func(t *testing.T) {
		if first.ID == "" {
			t.Skip("no message from step 4")
		}
		before := first.Unread
		m, err := p.GetMessage(ctx, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		again, err := p.GetMessage(ctx, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("fetched: body chars %d, rfc message-id present %v, attachments %d, unread before %v and after %v",
			len(m.BodyText), m.RFCMessageID != "", len(m.Attachments), before, again.Unread)
		if m.ID != first.ID || m.RFCMessageID == "" {
			t.Errorf("fetch returned the wrong message or no Message-ID")
		}
		if again.Unread != before {
			t.Error("reading changed the seen flag")
		}
	})

	t.Run("6_attachment", func(t *testing.T) {
		res, err := p.Search(ctx, provider.Query{HasAttachment: true, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		for _, sm := range res.Messages {
			m, err := p.GetMessage(ctx, sm.ID)
			if err != nil || len(m.Attachments) == 0 {
				continue
			}
			rc, meta, err := p.OpenAttachment(ctx, m.ID, m.Attachments[0].ID)
			if err != nil {
				t.Fatalf("OpenAttachment: %v", err)
			}
			n, err := io.Copy(io.Discard, rc)
			rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("attachment: %d bytes read, %d declared, mime %q", n, meta.Size, meta.MIMEType)
			if n == 0 {
				t.Error("attachment read zero bytes")
			}
			return
		}
		t.Skip("no message with an attachment in the account; not exercised")
	})

	// Step 7: draft create, update, and the keyword on a fresh connection.
	t.Run("7_draft_round_trip", func(t *testing.T) {
		build := func(body string) []byte {
			raw, err := mailmsg.Build(mailmsg.Message{From: cfg.Address, To: []string{cfg.Address},
				Subject: fmt.Sprintf("moose acceptance %d", time.Now().UnixNano()), Body: body}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
		v1, v2 := build("draft one"), build("draft two")
		d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: v1})
		if err != nil {
			t.Fatalf("CreateDraft: %v", err)
		}
		cleaned := false
		defer func() {
			if !cleaned {
				_ = p.DeleteDraft(ctx, d.ID)
			}
		}()
		if _, err := p.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: v2}); err != nil {
			t.Fatalf("UpdateDraft: %v", err)
		}
		got, err := p.GetDraftRaw(ctx, d.ID)
		if err != nil {
			t.Fatalf("GetDraftRaw after update (keyword lookup on a new connection): %v", err)
		}
		t.Logf("after update the draft read back through its keyword; bytes equal the update: %v", bytes.Equal(got, v2))
		if !bytes.Contains(got, []byte("draft two")) {
			t.Error("the draft read back is not the updated one")
		}

		c := pbClient(t, pinnedCfg)
		list, err := c.List("", "*", nil).Collect()
		if err != nil {
			t.Fatal(err)
		}
		box := ""
		for _, ld := range list {
			for _, a := range ld.Attrs {
				if a == imap.MailboxAttrDrafts {
					box = ld.Mailbox
				}
			}
		}
		if box == "" {
			t.Fatal("no mailbox carries \\Drafts")
		}
		sd, err := c.Select(box, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			t.Fatal(err)
		}
		star := false
		for _, f := range sd.PermanentFlags {
			star = star || f == imap.FlagWildcard
		}
		t.Logf("drafts mailbox %q: PERMANENTFLAGS includes \\*: %v", box, star)
		if sd.NumMessages == 0 {
			t.Fatal("the draft is not in the drafts mailbox")
		}
		var all imap.SeqSet
		all.AddRange(1, 0)
		bufs, err := c.Fetch(all, &imap.FetchOptions{UID: true, Flags: true}).Collect()
		if err != nil {
			t.Fatal(err)
		}
		kept, count := false, 0
		for _, b := range bufs {
			if hasFlag(b.Flags, imap.Flag("$moose-d-"+d.ID)) {
				kept = true
				count++
			}
		}
		t.Logf("keyword $moose-d-<token> survived the update and a re-select: %v; messages carrying it: %d", kept, count)
		if !kept || count != 1 {
			t.Errorf("keyword survival: kept %v on %d messages, want true on exactly 1", kept, count)
		}
		if err := p.DeleteDraft(ctx, d.ID); err != nil {
			t.Errorf("DeleteDraft: %v", err)
		}
		cleaned = true
	})

	// Step 8: the send engine, live off, over a real Bridge draft: it must end
	// in would_send and never reach SMTP.
	t.Run("8_dry_run_send", func(t *testing.T) {
		st, err := sqlite.OpenStore(ctx, t.TempDir()+"/e.db")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		seal, err := envelope.NewLocal(bytes.Repeat([]byte("k"), 32))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		acct := store.Account{Owner: "owner", ID: "acc_proton", Provider: store.ProviderSMTPIMAP, ProviderUID: cfg.Address, Address: cfg.Address,
			Nickname: "Proton", Status: store.StatusOK, SendEnabled: true, HourlyCap: 10, Created: now, Updated: now}
		if err := st.CreateAccount(ctx, acct); err != nil {
			t.Fatal(err)
		}
		ap := flowtest.New()
		counting := &pbCounting{Provider: p}
		svc := &sendflow.Service{Store: st, Seal: seal, Approver: ap, Providers: pbProviders{acct.ID: counting},
			ReceiptKey: ap.PublicKeyPEM(), RPID: flowtest.RPID, Live: false}
		raw, err := mailmsg.Build(mailmsg.Message{From: cfg.Address, To: []string{cfg.Address},
			Subject: fmt.Sprintf("moose acceptance dry run %d", time.Now().UnixNano()), Body: "dry run"}, now)
		if err != nil {
			t.Fatal(err)
		}
		d, err := p.CreateDraft(ctx, provider.DraftInput{Raw: raw})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.DeleteDraft(ctx, d.ID) }()
		out, err := svc.RequestSend(ctx, sendflow.RequestIn{Account: acct, FromAddress: acct.Address, DraftIDs: []string{d.ID}})
		if err != nil || len(out.Items) != 1 {
			t.Fatalf("RequestSend: err %v, items %d, want 1 item", err, len(out.Items))
		}
		ap.Approve(out.Items[0].RequestID)
		res, err := svc.Status(ctx, "owner", out.Items[0].RequestID)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("status %q, dry run %v, SendDraft calls %d", res.Status, res.DryRun, counting.sends)
		if res.Status != store.SendWouldSend || !res.DryRun || counting.sends != 0 {
			t.Fatalf("status %q dry_run %v sends %d, want would_send, true, 0", res.Status, res.DryRun, counting.sends)
		}
	})

	// Step 9: one real send over Bridge SMTP through SendDraft, the same function
	// the approved-send path uses. Inert unless a recipient is given; it does
	// NOT exercise the approval flow, only transport, Bridge auth, the
	// Message-ID Bridge keeps and whether Sent ends up with a duplicate.
	t.Run("9_real_send", func(t *testing.T) {
		to := pbEnv("REAL_SEND_TO")
		if to == "" {
			t.Skip("PROTON_BRIDGE_REAL_SEND_TO is not set; no mail is sent")
		}
		from := cfg.Address
		for _, v := range []string{to, from} {
			if v == "" || strings.ContainsAny(v, "\r\n") {
				t.Fatal("recipient and sender must be non-empty single-line addresses")
			}
		}
		subject := "moose proton bridge test " + time.Now().UTC().Format("20060102T150405Z")
		wantID := "<moose-bridge-test-" + time.Now().UTC().Format("20060102T150405.000000000") + "@moose.invalid>"
		raw := []byte("From: " + from + "\r\nTo: " + to + "\r\nSubject: " + subject + "\r\nMessage-ID: " + wantID +
			"\r\nDate: " + time.Now().Format(time.RFC1123Z) +
			"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
			"Test message from the moose Proton Bridge acceptance harness. No action needed.\r\n")
		sent, err := p.SendDraft(ctx, raw, "")
		if err != nil {
			t.Fatalf("SendDraft: %v", err)
		}
		t.Logf("sent; SendDraft returned the submitted Message-ID: %v", sent.MessageID == wantID)
		if sent.MessageID != wantID {
			t.Errorf("SendDraft did not return the submitted Message-ID")
		}
		// Bridge indexes its own Sent copy after about 30 s.
		time.Sleep(40 * time.Second)
		res, err := p.Search(ctx, provider.Query{Mailbox: provider.MailboxSent, Subject: subject, Limit: 10})
		if err != nil {
			t.Fatalf("search Sent: %v", err)
		}
		t.Logf("Sent holds %d message(s) with the test subject (1 means no duplicate; 2 means Bridge files its own copy and appendSent adds another)", len(res.Messages))
		preserved := false
		for i, m := range res.Messages {
			t.Logf("  sent copy %d: Message-ID preserved %v, present %v", i+1, m.RFCMessageID == wantID, m.RFCMessageID != "")
			preserved = preserved || m.RFCMessageID == wantID
		}
		if len(res.Messages) == 0 || !preserved {
			t.Errorf("Sent has %d copies and Message-ID preserved %v; want at least one copy that keeps it", len(res.Messages), preserved)
		}
	})
}

type pbProviders map[string]provider.Provider

func (m pbProviders) Provider(_ context.Context, a store.Account) (provider.Provider, error) {
	if v, ok := m[a.ID]; ok {
		return v, nil
	}
	return nil, errors.New("no provider for " + a.ID)
}

// pbCounting counts SendDraft, the only call that reaches SMTP.
type pbCounting struct {
	*Provider
	sends int
}

func (c *pbCounting) SendDraft(ctx context.Context, raw []byte, threadID string) (provider.SentMessage, error) {
	c.sends++
	return c.Provider.SendDraft(ctx, raw, threadID)
}

func hasFlag(flags []imap.Flag, f imap.Flag) bool {
	for _, x := range flags {
		if strings.EqualFold(string(x), string(f)) {
			return true
		}
	}
	return false
}
