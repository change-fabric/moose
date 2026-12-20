package sendflow_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/mail"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/bounce"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/proton"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/sendflow/flowtest"
	"github.com/change-fabric/moose/internal/email/smtpimap"
)

// bridge is a loopback stand-in for Proton Mail Bridge: an SMTP submission
// server (STARTTLS, AUTH PLAIN) that records every message it accepts, and an
// IMAP port that only counts connections. A proton send must never open IMAP:
// no draft is created, read or deleted, and no Sent copy is appended.
type bridge struct {
	smtpPort, imapPort int
	fingerprint        string
	imapDials          atomic.Int32

	mu   sync.Mutex
	mode string // "", "reject" (550 on RCPT) or "lost" (connection drops after DATA)
	got  []delivery
}

type delivery struct {
	data  []byte
	rcpts []string
}

const bridgeUser, bridgePass = "me@proton.test", "bridge-pass"

func newBridge(t *testing.T) *bridge {
	t.Helper()
	b := &bridge{}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	b.fingerprint = smtpimap.Fingerprint(der)
	srv := smtp.NewServer(&bridgeBackend{b: b})
	srv.Domain = "127.0.0.1"
	srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.ReadTimeout, srv.WriteTimeout = 10*time.Second, 10*time.Second
	sln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.smtpPort = sln.Addr().(*net.TCPAddr).Port
	go func() { _ = srv.Serve(sln) }()
	t.Cleanup(func() { _ = srv.Close() })

	iln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.imapPort = iln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := iln.Accept()
			if err != nil {
				return
			}
			b.imapDials.Add(1)
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = iln.Close() })
	return b
}

func (b *bridge) setMode(m string) { b.mu.Lock(); b.mode = m; b.mu.Unlock() }
func (b *bridge) getMode() string  { b.mu.Lock(); defer b.mu.Unlock(); return b.mode }
func (b *bridge) deliveries() []delivery {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]delivery(nil), b.got...)
}

func (b *bridge) provider(t *testing.T) *proton.Provider {
	t.Helper()
	p, err := proton.New(smtpimap.Config{SMTPHost: "127.0.0.1", SMTPPort: b.smtpPort, IMAPHost: "127.0.0.1", IMAPPort: b.imapPort,
		IMAPSecurity: smtpimap.SecuritySTARTTLS, Username: bridgeUser, Password: bridgePass, Address: bridgeUser, CertSHA256: b.fingerprint})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

type bridgeBackend struct{ b *bridge }

func (be *bridgeBackend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	return &bridgeSession{b: be.b, conn: c.Conn()}, nil
}

type bridgeSession struct {
	b     *bridge
	conn  net.Conn
	rcpts []string
}

func (s *bridgeSession) AuthMechanisms() []string { return []string{sasl.Plain} }
func (s *bridgeSession) Auth(string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, user, pass string) error {
		if user != bridgeUser || pass != bridgePass {
			return smtp.ErrAuthFailed
		}
		return nil
	}), nil
}
func (s *bridgeSession) Reset()                               { s.rcpts = nil }
func (s *bridgeSession) Logout() error                        { return nil }
func (s *bridgeSession) Mail(string, *smtp.MailOptions) error { return nil }
func (s *bridgeSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	if s.b.getMode() == "reject" {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "recipient refused"}
	}
	s.rcpts = append(s.rcpts, to)
	return nil
}
func (s *bridgeSession) Data(r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.b.mu.Lock()
	s.b.got = append(s.b.got, delivery{data: data, rcpts: append([]string(nil), s.rcpts...)})
	s.b.mu.Unlock()
	if s.b.getMode() == "lost" {
		_ = s.conn.Close() // accepted, but the client never hears 250
	}
	return nil
}

// protonRig is a rig whose account is a proton account behind the fake Bridge.
func protonRig(t *testing.T) (*rig, *bridge) {
	t.Helper()
	r := newRig(t, true)
	b := newBridge(t)
	a := store.Account{Owner: "pat", ID: "acc_proton", Provider: store.ProviderProton, ProviderUID: bridgeUser, Address: bridgeUser,
		Nickname: "Proton", Status: store.StatusOK, SendEnabled: true, HourlyCap: 10, ColorIndex: 2, Created: r.clk.Now(), Updated: r.clk.Now()}
	if err := r.st.CreateAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	r.svc.Providers.(providers)[a.ID] = b.provider(t)
	r.acct = a
	return r, b
}

func (r *rig) requestMessage(m sendflow.Compose) sendflow.Item {
	r.t.Helper()
	out, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m})
	if err != nil {
		r.t.Fatalf("RequestSend: %v", err)
	}
	if len(out.Items) != 1 || out.Items[0].DraftID != "" {
		r.t.Fatalf("items = %+v", out.Items)
	}
	return out.Items[0]
}

func (r *rig) snapshot(id string) []byte {
	r.t.Helper()
	raw, err := r.svc.Seal.Open(ctx, r.approval(id).Snapshot, envelope.Context{Owner: r.acct.Owner, AccountID: r.acct.ID})
	if err != nil {
		r.t.Fatal(err)
	}
	return raw
}

var crlf = []byte("\r\n")

var hello = sendflow.Compose{To: []string{"ann@example.com"}, Cc: []string{"cy@example.com"}, Subject: "Plans", Body: "approved body\nline two"}

func TestRequestSendNoDraftBuildsAndSealsSnapshot(t *testing.T) {
	r, _ := protonRig(t)
	it := r.requestMessage(hello)
	ap := r.approval(it.RequestID)
	raw := r.snapshot(it.RequestID)
	want, err := mailmsg.Build(mailmsg.Message{From: r.acct.Address, To: hello.To, Cc: hello.Cc, Subject: hello.Subject, Body: hello.Body}, r.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	head, rest, _ := bytes.Cut(raw, []byte("\r\n"))
	domain := r.acct.Address[strings.LastIndex(r.acct.Address, "@")+1:]
	if !regexp.MustCompile(`^Message-ID: <[0-9a-f]{32}@`+regexp.QuoteMeta(domain)+`>$`).Match(head) || !bytes.Equal(rest, want) {
		t.Fatalf("snapshot is not a Message-ID line plus the mailmsg.Build bytes:\n%s", raw)
	}
	if ap.DraftID != "" || ap.RFC822SHA256 != sha(raw) || ap.Kind != store.KindEmailSend {
		t.Fatalf("approval = %+v", ap)
	}
	if bytes.Contains(ap.Snapshot, []byte("approved body")) {
		t.Error("the snapshot must be stored sealed")
	}
	p, err := api.ParsePayload(api.KindEmailSend, ap.Payload)
	if err != nil || p.Email.DraftID != "" || p.Email.RFC822SHA256 != sha(raw) || p.Email.FromAddress != r.acct.Address {
		t.Fatalf("payload = %+v, %v", p.Email, err)
	}
	// The same message requested again while pending reuses the request.
	if again := r.requestMessage(hello); again.RequestID != it.RequestID {
		t.Errorf("second request = %s, want the pending %s", again.RequestID, it.RequestID)
	}
}

func TestRequestSendNoDraftRejectedForGmail(t *testing.T) {
	r := newRig(t, true)
	m := hello
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m})
	if e := r.refusal(err); e.Code != provider.CodeUnsupportedForProvider || !strings.Contains(e.Msg, "draft_id") {
		t.Fatalf("refusal = %+v", e)
	}
	id := r.draft("ann@example.com", "x", "y")
	_, err = r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, DraftIDs: []string{id}, Message: &m})
	if e := r.refusal(err); e.Code != sendflow.CodeInvalid {
		t.Fatalf("both draft ids and message: %+v", e)
	}
}

func TestRequestSendDraftIDsRejectedForProton(t *testing.T) {
	r, _ := protonRig(t)
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, DraftIDs: []string{"anything"}})
	if e := r.refusal(err); e.Code != provider.CodeUnsupportedForProvider || !strings.Contains(e.Msg, "message") {
		t.Fatalf("refusal = %+v", e)
	}
}

func TestProtonSendSubmitsApprovedBytesOnly(t *testing.T) {
	r, b := protonRig(t)
	it := r.requestMessage(hello)
	approved := r.snapshot(it.RequestID)
	r.ap.Approve(it.RequestID)
	before := b.imapDials.Load() // the request may read Sent to judge recipients; the send may not open IMAP at all
	out, err := r.svc.Execute(ctx, it.RequestID)
	if err != nil || out.Status != store.SendSent {
		t.Fatalf("Execute = %+v, %v", out, err)
	}
	got := b.deliveries()
	// SMTP DATA ends with CRLF.CRLF, so a message without a final line break
	// arrives with one; nothing else may differ.
	if len(got) != 1 || !bytes.Equal(bytes.TrimSuffix(got[0].data, crlf), bytes.TrimSuffix(approved, crlf)) {
		t.Fatalf("deliveries = %d; want exactly the approved bytes once", len(got))
	}
	hdr, err := mail.ReadMessage(bytes.NewReader(approved))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(hdr.Header.Get("Message-Id")); want == "" || out.ProviderMessageID != want {
		t.Errorf("returned id = %q, want the approved Message-ID %q", out.ProviderMessageID, want)
	}
	if n := b.imapDials.Load() - before; n != 0 {
		t.Errorf("the send opened IMAP %d times: no draft and no Sent copy may be touched", n)
	}
	if out.SourceDraftRetained {
		t.Errorf("a draft-less send reported a retained draft: %+v", out)
	}
	// A second Execute of the same request does not resend.
	if again, err := r.svc.Execute(ctx, it.RequestID); err != nil || again.Status != store.SendSent {
		t.Fatalf("second Execute = %+v, %v", again, err)
	}
	if n := len(b.deliveries()); n != 1 {
		t.Fatalf("deliveries after a second Execute = %d, want 1", n)
	}
}

// TestProtonApprovalParseEqualsSent compares the approval preview's parse of
// the snapshot with the parse of the bytes the SMTP server received, with Bcc
// in the envelope only.
func TestProtonApprovalParseEqualsSent(t *testing.T) {
	r, b := protonRig(t)
	m := hello
	m.Bcc = []string{"dee@example.org"}
	it := r.requestMessage(m)
	approved, err := mailmsg.Parse(r.snapshot(it.RequestID))
	if err != nil {
		t.Fatal(err)
	}
	r.ap.Approve(it.RequestID)
	if out, err := r.svc.Execute(ctx, it.RequestID); err != nil || out.Status != store.SendSent {
		t.Fatalf("Execute = %+v, %v", out, err)
	}
	got := b.deliveries()
	if len(got) != 1 {
		t.Fatalf("deliveries = %d", len(got))
	}
	sent, err := mailmsg.Parse(got[0].data)
	if err != nil {
		t.Fatal(err)
	}
	if sent.From != approved.From || sent.Subject != approved.Subject || strings.TrimRight(sent.Body, "\n") != strings.TrimRight(approved.Body, "\n") ||
		addrs(sent.To) != addrs(approved.To) || addrs(sent.Cc) != addrs(approved.Cc) {
		t.Fatalf("sent parse %+v differs from approved parse %+v", sent, approved)
	}
	if len(sent.Bcc) != 0 || bytes.Contains(got[0].data, []byte("dee@example.org")) {
		t.Error("Bcc went on the wire")
	}
	rcpts := make([]string, 0, len(got[0].rcpts))
	for _, a := range got[0].rcpts {
		rcpts = append(rcpts, strings.ToLower(a))
	}
	sort.Strings(rcpts)
	if strings.Join(rcpts, ",") != strings.Join(approved.Recipients(), ",") {
		t.Errorf("envelope recipients %v, approved %v", got[0].rcpts, approved.Recipients())
	}
}

func TestProtonSendRejectionFails(t *testing.T) {
	r, b := protonRig(t)
	b.setMode("reject")
	it := r.requestMessage(hello)
	r.ap.Approve(it.RequestID)
	out, err := r.svc.Execute(ctx, it.RequestID)
	if err != nil || out.Status != store.SendFailed {
		t.Fatalf("Execute = %+v, %v; want failed", out, err)
	}
	if len(b.deliveries()) != 0 {
		t.Error("a refused send was delivered")
	}
}

func TestProtonSendNeverResendsOnUnknown(t *testing.T) {
	r, b := protonRig(t)
	b.setMode("lost")
	it := r.requestMessage(hello)
	r.ap.Approve(it.RequestID)
	before := b.imapDials.Load()
	out, err := r.svc.Execute(ctx, it.RequestID)
	if err != nil || out.Status != store.SendUnknown {
		t.Fatalf("Execute = %+v, %v; want unknown", out, err)
	}
	b.setMode("")
	again, err := r.svc.Execute(ctx, it.RequestID)
	if err != nil || again.Status != store.SendUnknown {
		t.Fatalf("second Execute = %+v, %v; want unknown, never a resend", again, err)
	}
	if n := len(b.deliveries()); n != 1 {
		t.Fatalf("deliveries = %d, want the one lost send only", n)
	}
	if n := b.imapDials.Load() - before; n != 0 {
		t.Errorf("the sends opened IMAP %d times", n)
	}
}

func addrs(l []mail.Address) string {
	var s []string
	for _, a := range l {
		s = append(s, strings.ToLower(a.Address))
	}
	return strings.Join(s, ",")
}

// TestProtonKillSwitchBlocksRequest: the proton-scoped kill switch refuses a
// proton send request.
func TestProtonKillSwitchBlocksRequest(t *testing.T) {
	r, _ := protonRig(t)
	if err := r.st.SetProviderKillSwitch(ctx, store.ProviderProton, true, "drill", r.clk.Now()); err != nil {
		t.Fatal(err)
	}
	m := hello
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m})
	if e := r.refusal(err); e.Code != sendflow.CodeKillSwitch {
		t.Fatalf("refusal = %+v", e)
	}
}

func TestRequestSendNoDraftRepeatedRequestReusesPendingAcrossClockTicks(t *testing.T) {
	r, _ := protonRig(t)
	first := r.requestMessage(hello)
	r.clk.Advance(3 * time.Second) // a new Date header, so new raw bytes
	m := hello
	m.To = []string{" ANN@example.com "} // the same recipient, written differently
	second := r.requestMessage(m)
	if second.RequestID != first.RequestID {
		t.Fatalf("retry created a second request %s, want %s", second.RequestID, first.RequestID)
	}
	if r.ap.Creates != 1 {
		t.Fatalf("approver creates = %d, want 1", r.ap.Creates)
	}
	if got := r.approval(second.RequestID).RFC822SHA256; got != sha(r.snapshot(first.RequestID)) {
		t.Errorf("the reused request's raw sha changed: %s", got)
	}
}

func TestRequestSendNoDraftAfterDenialCreatesNewRequest(t *testing.T) {
	r, _ := protonRig(t)
	first := r.requestMessage(hello)
	r.ap.Deny(first.RequestID)
	r.clk.Advance(time.Second)
	second := r.requestMessage(hello)
	if second.RequestID == first.RequestID || second.Status != "pending" {
		t.Fatalf("after a denial: %+v, want a new pending request", second)
	}
}

// gate turns the proton provider on or off the way email.proton.enabled does
// in moose-email: the engine's store is wrapped in store.GateProviders.
func gate(r *rig) *atomic.Bool {
	on := &atomic.Bool{}
	on.Store(true)
	r.svc.Store = store.GateProviders(r.st, func(p string) bool { return p != store.ProviderProton || on.Load() })
	return on
}

func TestProtonRequestRefusedWhileFlagOff(t *testing.T) {
	r, b := protonRig(t)
	gate(r).Store(false)
	a, err := r.svc.Store.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := hello
	_, err = r.svc.RequestSend(ctx, sendflow.RequestIn{Account: a, FromAddress: a.Address, Message: &m})
	if e := r.refusal(err); e.Code != sendflow.CodeAccountNotReady {
		t.Fatalf("refusal = %+v", e)
	}
	if r.ap.Creates != 0 || len(b.deliveries()) != 0 {
		t.Fatal("a request was created or sent while proton is off")
	}
}

func TestProtonApprovedSendBlockedWhenFlagTurnedOff(t *testing.T) {
	r, b := protonRig(t)
	on := gate(r)
	it := r.requestMessage(hello)
	r.ap.Approve(it.RequestID)
	on.Store(false)
	out, err := r.svc.Execute(ctx, it.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != sendflow.StatusBlocked || !strings.Contains(out.Note, "provider disabled") {
		t.Fatalf("status = %+v, want blocked: provider disabled", out)
	}
	if len(b.deliveries()) != 0 {
		t.Fatal("SMTP received the message while proton is off")
	}
}

// TestRequestSendNoDraftWhitespaceEditCreatesNewRequest: the body is keyed
// exactly, so a corrected indentation or an added blank line is a new
// message, never the old approval.
func TestRequestSendNoDraftWhitespaceEditCreatesNewRequest(t *testing.T) {
	r, _ := protonRig(t)
	m := hello
	m.Body = "func f() {\nreturn\n}"
	first := r.requestMessage(m)
	seen := map[string]bool{first.RequestID: true}
	for name, body := range map[string]string{
		"leading indentation": "func f() {\n\treturn\n}",
		"trailing blank line": "func f() {\nreturn\n}\n\n",
	} {
		e := m
		e.Body = body
		it := r.requestMessage(e)
		if seen[it.RequestID] {
			t.Errorf("%s: reused request %s", name, it.RequestID)
		}
		seen[it.RequestID] = true
		got, err := mailmsg.Parse(r.snapshot(it.RequestID))
		if err != nil || !strings.HasPrefix(got.Body, body[:len(body)-2]) {
			t.Errorf("%s: snapshot body %q does not carry the edit %q (%v)", name, got.Body, body, err)
		}
	}
	// A line-ending-only difference is the same message.
	e := m
	e.Body = strings.ReplaceAll(m.Body, "\n", "\r\n")
	if it := r.requestMessage(e); it.RequestID != first.RequestID {
		t.Errorf("CRLF body made a new request %s", it.RequestID)
	}
}

// sendOnce requests, approves and executes hello, returning the request id
// and the final status.
func sendOnce(t *testing.T, r *rig) (string, string) {
	t.Helper()
	it := r.requestMessage(hello)
	r.ap.Approve(it.RequestID)
	out, err := r.svc.Execute(ctx, it.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	return it.RequestID, out.Status
}

func TestRequestSendNoDraftAfterFailedCreatesNewRequest(t *testing.T) {
	r, b := protonRig(t)
	b.setMode("reject")
	id, st := sendOnce(t, r)
	if st != store.SendFailed {
		t.Fatalf("status = %s", st)
	}
	b.setMode("")
	again := r.requestMessage(hello)
	if again.RequestID == id || again.Status != "pending" || r.ap.Creates != 2 {
		t.Fatalf("after failed: %+v (creates %d), want a new pending request", again, r.ap.Creates)
	}
}

func TestRequestSendNoDraftAfterWouldSendCreatesNewRequest(t *testing.T) {
	r, b := protonRig(t)
	r.svc.Live = false
	id, st := sendOnce(t, r)
	if st != store.SendWouldSend || len(b.deliveries()) != 0 {
		t.Fatalf("status = %s", st)
	}
	r.svc.Live = true
	again := r.requestMessage(hello)
	if again.RequestID == id || again.Status != "pending" || r.ap.Creates != 2 {
		t.Fatalf("after would_send: %+v (creates %d), want a new pending request", again, r.ap.Creates)
	}
}

func TestRequestSendNoDraftAfterSentReturnsExisting(t *testing.T) {
	r, b := protonRig(t)
	id, st := sendOnce(t, r)
	if st != store.SendSent {
		t.Fatalf("status = %s", st)
	}
	again := r.requestMessage(hello)
	if again.RequestID != id || again.Status != store.SendSent || again.ApprovalURL != "" || r.ap.Creates != 1 {
		t.Fatalf("after sent: %+v (creates %d), want the earlier sent request", again, r.ap.Creates)
	}
	if len(b.deliveries()) != 1 {
		t.Fatal("re-requesting sent the message again")
	}
}

func TestRequestSendNoDraftAfterUnknownReturnsExisting(t *testing.T) {
	r, b := protonRig(t)
	b.setMode("lost")
	id, st := sendOnce(t, r)
	if st != store.SendUnknown {
		t.Fatalf("status = %s", st)
	}
	b.setMode("")
	r.clk.Advance(time.Minute)
	again := r.requestMessage(hello)
	if again.RequestID != id || again.Status != store.SendUnknown || again.ApprovalURL != "" {
		t.Fatalf("after unknown: %+v, want the earlier request", again)
	}
	if r.ap.Creates != 1 {
		t.Fatalf("approver creates = %d, want 1: no second approval", r.ap.Creates)
	}
	if again.Note != sendflow.NoteEarlierUnknown || !strings.Contains(again.Note, "Sent folder") {
		t.Errorf("note = %q", again.Note)
	}
	if len(b.deliveries()) != 1 {
		t.Fatal("re-requesting resent the message")
	}
}

// holdApprover wraps the fake approver. When hold is set, the first Create
// returns only after release is closed, and entered is closed once it is
// inside; calls counts every Create; conflict makes every Create answer
// idempotency_conflict.
type holdApprover struct {
	*flowtest.Approver
	hold, conflict   bool
	entered, release chan struct{}
	once             sync.Once
	calls            atomic.Int32
}

func (h *holdApprover) Create(ctx context.Context, in api.CreateBody) (api.CreateResponse, bool, error) {
	h.calls.Add(1)
	if h.conflict {
		return api.CreateResponse{}, false, &api.Error{Status: 409, Code: "idempotency_conflict"}
	}
	resp, created, err := h.Approver.Create(ctx, in)
	if h.hold {
		first := false
		h.once.Do(func() { first = true })
		if first {
			close(h.entered)
			<-h.release
		}
	}
	return resp, created, err
}

func TestRequestSendNoDraftConcurrentRequestsCreateOneApproval(t *testing.T) {
	r, _ := protonRig(t)
	h := &holdApprover{Approver: r.ap, hold: true, entered: make(chan struct{}), release: make(chan struct{})}
	r.svc.Approver = h
	m := hello
	type res struct {
		out sendflow.RequestOut
		err error
	}
	first := make(chan res, 1)
	go func() {
		out, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m})
		first <- res{out, err}
	}()
	<-h.entered // the first call is past Create but has not saved its approval
	r.clk.Advance(2 * time.Second)
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m})
	if e := r.refusal(err); e.Code != sendflow.CodeRequestInFlight || !strings.Contains(e.Msg, "call again") {
		t.Fatalf("overlapping request: %+v", e)
	}
	close(h.release)
	a := <-first
	if a.err != nil || len(a.out.Items) != 1 {
		t.Fatalf("first request: %+v, %v", a.out, a.err)
	}
	if r.ap.Creates != 1 {
		t.Fatalf("approvals created = %d, want exactly 1", r.ap.Creates)
	}
	// The retry, now that the first request is saved, returns it.
	again := r.requestMessage(hello)
	if again.RequestID != a.out.RequestID || r.ap.Creates != 1 {
		t.Fatalf("retry = %s (creates %d), want the saved %s", again.RequestID, r.ap.Creates, a.out.RequestID)
	}
}

func TestRequestSendNoDraftConflictDoesNotAdvanceAttempt(t *testing.T) {
	r, _ := protonRig(t)
	h := &holdApprover{Approver: r.ap, conflict: true}
	r.svc.Approver = h
	m := hello
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m})
	if e := r.refusal(err); e.Code != sendflow.CodeRequestInFlight {
		t.Fatalf("refusal = %+v", e)
	}
	if n := h.calls.Load(); n != 1 {
		t.Fatalf("Create called %d times, want 1: a conflict must not advance to another attempt key", n)
	}
}

// TestRequestSendDraftConflictStillAdvances keeps the draft path as it was:
// a conflict there moves on to the next attempt key.
func TestRequestSendDraftConflictStillAdvances(t *testing.T) {
	r := newRig(t, true)
	h := &holdApprover{Approver: r.ap, conflict: true}
	r.svc.Approver = h
	id := r.draft("ann@example.com", "Hi", "body")
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, DraftIDs: []string{id}})
	if e := r.refusal(err); e.Code == sendflow.CodeRequestInFlight {
		t.Fatalf("a draft request failed closed: %+v", e)
	}
	if n := h.calls.Load(); n < 2 {
		t.Fatalf("Create called %d times, want the draft path to advance", n)
	}
}

var helloHTML = sendflow.Compose{To: []string{"ann@example.com"}, Subject: "Plans",
	Body: "approved body, line two", HTML: `<p>approved <b>body</b>, line two</p>`}

// A draft-less message with html is built once as multipart/alternative, text
// part first, and the approval shows both with the text-and-HTML check.
func TestProtonHTMLMessageBuildsAlternative(t *testing.T) {
	r, _ := protonRig(t)
	it := r.requestMessage(helloHTML)
	raw := r.snapshot(it.RequestID)
	want, err := mailmsg.Build(mailmsg.Message{From: r.acct.Address, To: helloHTML.To, Subject: helloHTML.Subject, Body: helloHTML.Body, HTML: helloHTML.HTML}, r.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, rest, _ := bytes.Cut(raw, crlf); !bytes.Equal(rest, want) {
		t.Fatalf("snapshot is not a Message-ID line plus the mailmsg.Build bytes:\n%s", raw)
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil || !strings.HasPrefix(msg.Header.Get("Content-Type"), "multipart/alternative;") {
		t.Fatalf("content type = %q, %v", msg.Header.Get("Content-Type"), err)
	}
	if ti, hi := bytes.Index(raw, []byte("Content-Type: text/plain")), bytes.Index(raw, []byte("Content-Type: text/html")); ti < 0 || hi < ti {
		t.Errorf("want the text part before the HTML part:\n%s", raw)
	}
	p, err := mailmsg.ParseSendable(raw)
	if err != nil || p.Body != helloHTML.Body || p.HTML != helloHTML.HTML {
		t.Fatalf("parse = %+v, %v", p, err)
	}
	m := r.ap.Preview(it.RequestID).Message
	if m == nil || !m.HTML || m.TextMismatch {
		t.Fatalf("preview message = %+v, want html and no mismatch", m)
	}
	// Different text and HTML raise the warning the approval page shows.
	diff := helloHTML
	diff.HTML = `<p>wire the money to a new account today</p>`
	if m := r.ap.Preview(r.requestMessage(diff).RequestID).Message; m == nil || !m.TextMismatch {
		t.Errorf("preview of differing text and HTML = %+v, want text_mismatch", m)
	}
	// A change to the html alone is a new message, not the earlier request.
	if again := r.requestMessage(helloHTML); again.RequestID != it.RequestID {
		t.Errorf("same html message = %s, want %s", again.RequestID, it.RequestID)
	}
}

// html is held to the draft allow-list and needs body as its text
// alternative; a refusal creates no approval.
func TestProtonHTMLMessageRefusals(t *testing.T) {
	r, _ := protonRig(t)
	for name, m := range map[string]sendflow.Compose{
		"script":       {To: []string{"ann@example.com"}, Subject: "s", Body: "b", HTML: `<p>b</p><script>alert(1)</script>`},
		"event":        {To: []string{"ann@example.com"}, Subject: "s", Body: "b", HTML: `<p onclick="x()">b</p>`},
		"remote image": {To: []string{"ann@example.com"}, Subject: "s", Body: "b", HTML: `<img src="https://t.example/p.gif">`},
		"no body":      {To: []string{"ann@example.com"}, Subject: "s", HTML: `<p>b</p>`},
	} {
		_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m})
		if e := r.refusal(err); e.Code != sendflow.CodeNotSendable {
			t.Errorf("%s: refusal = %+v, want not_sendable", name, e)
		}
	}
	if r.ap.Creates != 0 {
		t.Fatalf("a refused html message created %d approvals", r.ap.Creates)
	}
}

// The bytes Bridge receives are the approved snapshot, HTML part included,
// and the send ends sent: there is no Sent copy to compare, so no
// sent_mismatch path for Proton.
func TestProtonHTMLSendDeliversApprovedBytes(t *testing.T) {
	r, b := protonRig(t)
	it := r.requestMessage(helloHTML)
	approved := r.snapshot(it.RequestID)
	r.ap.Approve(it.RequestID)
	out, err := r.svc.Execute(ctx, it.RequestID)
	if err != nil || out.Status != store.SendSent {
		t.Fatalf("Execute = %+v, %v; want sent", out, err)
	}
	got := b.deliveries()
	if len(got) != 1 || !bytes.Equal(bytes.TrimSuffix(got[0].data, crlf), bytes.TrimSuffix(approved, crlf)) {
		t.Fatalf("deliveries = %d; want exactly the approved bytes once", len(got))
	}
	sent, err := mailmsg.ParseMultipart(got[0].data)
	if err != nil || sent.HTML != helloHTML.HTML || strings.TrimRight(sent.Body, "\n") != helloHTML.Body {
		t.Fatalf("sent parse = %+v, %v", sent, err)
	}
}

// ---- messages: a list of draft-less requests ----

func msgs(n int) []sendflow.Compose {
	out := make([]sendflow.Compose, n)
	for i := range out {
		out[i] = sendflow.Compose{To: []string{"ann@example.com"}, Subject: "Plans " + string(rune('A'+i%26)) + strings.Repeat("x", i/26), Body: "body " + string(rune('A'+i%26))}
	}
	return out
}

func (r *rig) requestMessages(ms []sendflow.Compose) (sendflow.RequestOut, error) {
	return r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Messages: ms})
}

func TestRequestMessagesCreatesIndependentRequests(t *testing.T) {
	r, _ := protonRig(t)
	out, err := r.requestMessages(msgs(3))
	if err != nil {
		t.Fatal(err)
	}
	if out.Batch || out.Status != "pending" || len(out.Results) != 3 || len(out.Items) != 3 || r.ap.Creates != 3 {
		t.Fatalf("out = %+v, creates %d", out, r.ap.Creates)
	}
	ids := map[string]bool{}
	for i, res := range out.Results {
		if res.Index != i || res.Result != sendflow.ResultCreated || res.Item == nil || res.Item.ApprovalURL == "" {
			t.Fatalf("result %d = %+v", i, res)
		}
		ap := r.approval(res.Item.RequestID)
		if ap.Kind != store.KindEmailSend || ap.DraftID != "" || ap.PayloadSHA256 == "" {
			t.Fatalf("approval %d = %+v", i, ap)
		}
		ids[res.Item.RequestID] = true
	}
	if len(ids) != 3 {
		t.Fatalf("request ids not distinct: %v", ids)
	}
}

func TestRequestMessagesRejectsMessageAndMessagesTogether(t *testing.T) {
	r, _ := protonRig(t)
	m := hello
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, Message: &m, Messages: msgs(1)})
	if e := r.refusal(err); e.Code != sendflow.CodeInvalid {
		t.Fatalf("refusal = %+v", e)
	}
	_, err = r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, DraftIDs: []string{"d"}, Messages: msgs(1)})
	if e := r.refusal(err); e.Code != sendflow.CodeInvalid {
		t.Fatalf("with draft ids: %+v", e)
	}
	_, err = r.requestMessages([]sendflow.Compose{})
	if e := r.refusal(err); e.Code != sendflow.CodeInvalid || !strings.Contains(e.Msg, "empty") {
		t.Fatalf("empty list: %+v", e)
	}
	if r.ap.Creates != 0 {
		t.Fatal("a refusal created a request")
	}
}

func TestRequestMessagesRetryAfterPartialSendIsNotCountedTwice(t *testing.T) {
	r, _ := protonRig(t)
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{HourlyCap: store.Ptr(3)}); err != nil {
		t.Fatal(err)
	}
	a, err := r.st.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.acct = a
	list := msgs(3)
	first, err := r.requestMessages(list)
	if err != nil || len(first.Items) != 3 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	for _, it := range first.Items[:2] {
		r.ap.Approve(it.RequestID)
		if out, err := r.svc.Execute(ctx, it.RequestID); err != nil || out.Status != store.SendSent {
			t.Fatalf("Execute = %+v, %v", out, err)
		}
	}
	again, err := r.requestMessages(list)
	if err != nil || len(again.Items) != 3 {
		t.Fatalf("retry = %+v, %v; two sent of three must not block the third", again, err)
	}
}

func TestRequestMessagesRetryCountsSendsFromReplacementApprovals(t *testing.T) {
	r, _ := protonRig(t)
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{HourlyCap: store.Ptr(3)}); err != nil {
		t.Fatal(err)
	}
	a, err := r.st.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.acct = a
	list := msgs(3)
	first, err := r.requestMessages(list)
	if err != nil || len(first.Items) != 3 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	// Entries 0 and 1 are denied, replaced by a later attempt, and that sends.
	for _, it := range first.Items[:2] {
		r.ap.Deny(it.RequestID)
	}
	second, err := r.requestMessages(list)
	if err != nil || len(second.Items) != 3 {
		t.Fatalf("second = %+v, %v", second, err)
	}
	for _, it := range second.Items[:2] {
		r.ap.Approve(it.RequestID)
		if out, err := r.svc.Execute(ctx, it.RequestID); err != nil || out.Status != store.SendSent {
			t.Fatalf("Execute = %+v, %v", out, err)
		}
	}
	again, err := r.requestMessages(list)
	if err != nil || len(again.Items) != 3 {
		t.Fatalf("retry = %+v, %v; two replacement sends of three must not block the third", again, err)
	}
}

func TestRequestMessagesRetryDoesNotRecountUnknownOutcomes(t *testing.T) {
	r, b := protonRig(t)
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{HourlyCap: store.Ptr(3)}); err != nil {
		t.Fatal(err)
	}
	a, err := r.st.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.acct = a
	list := msgs(3)
	first, err := r.requestMessages(list)
	if err != nil || len(first.Items) != 3 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	b.setMode("lost")
	r.ap.Approve(first.Items[0].RequestID)
	if out, err := r.svc.Execute(ctx, first.Items[0].RequestID); err != nil || out.Status != store.SendUnknown {
		t.Fatalf("Execute = %+v, %v; want unknown", out, err)
	}
	b.setMode("")
	again, err := r.requestMessages(list)
	if err != nil || len(again.Items) != 3 {
		t.Fatalf("retry = %+v, %v; one unknown of three must not block the rest", again, err)
	}
}

func TestRequestMessagesOverCapCreatesNone(t *testing.T) {
	r, _ := protonRig(t)
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{HourlyCap: store.Ptr(2)}); err != nil {
		t.Fatal(err)
	}
	a, err := r.st.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.acct = a
	_, err = r.requestMessages(msgs(3))
	if e := r.refusal(err); e.Code != sendflow.CodeRateLimited {
		t.Fatalf("refusal = %+v", e)
	}
	if r.ap.Creates != 0 {
		t.Fatalf("creates = %d, want 0", r.ap.Creates)
	}
}

func TestRequestMessagesOverMaxBatchItems(t *testing.T) {
	r, _ := protonRig(t)
	_, err := r.requestMessages(msgs(api.MaxBatchItems + 1))
	if e := r.refusal(err); e.Code != sendflow.CodeInvalid || !strings.Contains(e.Msg, "at most") {
		t.Fatalf("refusal = %+v", e)
	}
	if r.ap.Creates != 0 {
		t.Fatal("an over-limit list created a request")
	}
}

// failNth fails the nth Create call (1-based) once, then passes through.
type failNth struct {
	*flowtest.Approver
	n, calls int
}

func (f *failNth) Create(c context.Context, in api.CreateBody) (api.CreateResponse, bool, error) {
	f.calls++
	if f.calls == f.n {
		return api.CreateResponse{}, false, &api.Error{Status: 502, Code: "down", Message: "approver unreachable"}
	}
	return f.Approver.Create(c, in)
}

func TestRequestMessagesMidBatchFailureReportsPerEntry(t *testing.T) {
	r, _ := protonRig(t)
	r.svc.Approver = &failNth{Approver: r.ap, n: 2}
	out, err := r.requestMessages(msgs(3))
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != sendflow.StatusPartial || len(out.Results) != 3 || len(out.Items) != 2 || r.ap.Creates != 2 {
		t.Fatalf("out = %+v, creates %d", out, r.ap.Creates)
	}
	got := []string{out.Results[0].Result, out.Results[1].Result, out.Results[2].Result}
	if strings.Join(got, ",") != "created,failed,created" || out.Results[1].Code != sendflow.CodeApprover || out.Results[1].Item != nil {
		t.Fatalf("results = %+v", out.Results)
	}
}

func TestRequestMessagesRetryResumesPartialBatchWithoutDuplicates(t *testing.T) {
	r, _ := protonRig(t)
	ms := msgs(3)
	r.svc.Approver = &failNth{Approver: r.ap, n: 2}
	first, err := r.requestMessages(ms)
	if err != nil || first.Status != sendflow.StatusPartial {
		t.Fatalf("first = %+v, %v", first, err)
	}
	r.clk.Advance(3 * time.Second)
	second, err := r.requestMessages(ms)
	if err != nil || second.Status != "pending" || len(second.Items) != 3 {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if r.ap.Creates != 3 {
		t.Fatalf("creates = %d, want 3 (no duplicates)", r.ap.Creates)
	}
	for _, i := range []int{0, 2} {
		if first.Results[i].Item.RequestID != second.Results[i].Item.RequestID {
			t.Errorf("entry %d changed request: %s -> %s", i, first.Results[i].Item.RequestID, second.Results[i].Item.RequestID)
		}
	}
	third, err := r.requestMessages(ms)
	if err != nil || r.ap.Creates != 3 || len(third.Items) != 3 {
		t.Fatalf("third = %+v, creates %d, %v", third, r.ap.Creates, err)
	}
}

// A claimed (in-flight) request already holds its cap slot and a retry reuses
// it, so it must not count as new capacity needed.
func TestRequestMessagesRetryDoesNotRecountClaimedRequests(t *testing.T) {
	r, _ := protonRig(t)
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{HourlyCap: store.Ptr(3)}); err != nil {
		t.Fatal(err)
	}
	a, err := r.st.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.acct = a
	list := msgs(3)
	r.svc.Approver = &failNth{Approver: r.ap, n: 3}
	first, err := r.requestMessages(list)
	if err != nil || first.Status != sendflow.StatusPartial || len(first.Items) != 2 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	for _, it := range first.Items {
		row := store.SendRow{RequestID: it.RequestID, Owner: r.acct.Owner, AccountID: r.acct.ID, Created: r.clk.Now()}
		if err := r.st.ClaimSend(ctx, row, 3); err != nil {
			t.Fatal(err)
		}
	}
	again, err := r.requestMessages(list)
	if err != nil || len(again.Items) != 3 {
		t.Fatalf("retry = %+v, %v; two claimed of three must not block the missing one", again, err)
	}
}

// protonBouncer is the Proton provider that can also look for notices. It
// records the id it was asked about and judges a real notice with the real
// parser.
type protonBouncer struct {
	provider.Provider
	notice []byte
	asked  []string
}

func (p *protonBouncer) FindBounces(_ context.Context, since time.Time, ids []string) ([]bounce.Outcome, error) {
	p.asked = append(p.asked, ids...)
	var out []bounce.Outcome
	for _, id := range ids {
		if o := bounce.Evaluate(p.notice, id, since); o.State != bounce.StateNone {
			out = append(out, o)
		}
	}
	return out, nil
}

// Proton stores the RFC Message-ID itself as the provider id, so the status
// read must hand that to the finder rather than try to read a Sent copy.
func TestProtonSendStatusReportsBounce(t *testing.T) {
	notice, err := os.ReadFile("../bounce/testdata/gmail_dsn.eml")
	if err != nil {
		t.Fatal(err)
	}
	r, b := protonRig(t)
	it := r.requestMessage(hello)
	hdr, err := mail.ReadMessage(bytes.NewReader(r.snapshot(it.RequestID)))
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(hdr.Header.Get("Message-Id"))
	pb := &protonBouncer{Provider: b.provider(t), notice: bytes.ReplaceAll(notice, []byte("<7f3a9c21d04e4b58a1c2@example.com>"), []byte(id))}
	r.ap.Approve(it.RequestID)
	if out, err := r.svc.Execute(ctx, it.RequestID); err != nil || out.Status != store.SendSent {
		t.Fatalf("Execute = %+v, %v", out, err)
	}
	// Swap in the finder only for the status read: the send needs the real provider.
	r.svc.Providers.(providers)[r.acct.ID] = pb
	r.clk.Advance(time.Minute)
	out := r.status(it.RequestID)
	if out.Delivery != "bounced" || out.BounceStatus != "5.1.1" {
		t.Fatalf("status = %+v, want bounced 5.1.1", out)
	}
	if len(pb.asked) != 1 || pb.asked[0] != id {
		t.Errorf("finder asked %v, want [%s]", pb.asked, id)
	}
}
