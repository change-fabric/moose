package smtpimap

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/change-fabric/moose/internal/email/provider/providertest"
)

const (
	testUser = "alice@qa.test"
	testPass = "test-password"
)

// ---- certificates ----

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "smtpimap test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool}
}

func (ca *testCA) leaf(t *testing.T, dns ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: dns[0]},
		DNSNames: dns, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// ---- the fixture: an in-process SMTP submission server and IMAPS server ----

type fixtureOpts struct {
	noSTARTTLS bool
	noKeywords bool
	noUIDPlus  bool
	noMove     bool
	// certNames are the DNS names of the certificate the fixture CA issues
	// the servers (default: localhost).
	certNames []string
	// serverCert overrides the certificate both servers present.
	serverCert *tls.Certificate
	// imapStartTLS serves IMAP in the clear and upgrades on STARTTLS;
	// imapPlain serves it in the clear with no STARTTLS at all.
	imapStartTLS bool
	imapPlain    bool
	// smtpImplicit serves SMTP over implicit TLS.
	smtpImplicit bool
	// maxTLS caps the TLS version both servers will speak.
	maxTLS uint16
}

type delivery struct {
	data  []byte
	from  string
	rcpts []string
}

type fixture struct {
	t        *testing.T
	ca       *testCA
	mem      *imapmemserver.Server
	user     *imapmemserver.User
	smtpPort int
	imapPort int
	imapWire *syncBuf

	mu              sync.Mutex
	mode            providertest.Failure
	authAttempts    int
	received        []delivery
	sentAppendFails bool
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newFixture(t *testing.T, opts ...func(*fixtureOpts)) *fixture {
	t.Helper()
	var o fixtureOpts
	for _, f := range opts {
		f(&o)
	}
	ca := newCA(t)
	names := o.certNames
	if len(names) == 0 {
		names = []string{"localhost"}
	}
	cert := ca.leaf(t, names...)
	if o.serverCert != nil {
		cert = *o.serverCert
	}
	tlsCfg := &tls.Config{Certificates: []tls.Certificate{cert}}
	if o.maxTLS != 0 {
		tlsCfg.MinVersion, tlsCfg.MaxVersion = tls.VersionTLS10, o.maxTLS
	}
	f := &fixture{t: t, ca: ca, imapWire: &syncBuf{}}

	// IMAPS.
	f.mem = imapmemserver.New()
	f.user = imapmemserver.NewUser(testUser, testPass)
	for _, name := range []string{"INBOX", "Sent", "Drafts", "Trash"} {
		if err := f.user.Create(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	f.mem.AddUser(f.user)
	caps := imap.CapSet{imap.CapIMAP4rev1: {}}
	if !o.noUIDPlus {
		caps[imap.CapUIDPlus] = struct{}{}
	}
	if !o.noMove {
		caps[imap.CapMove] = struct{}{}
	}
	iopts := &imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &memSession{Session: f.mem.NewSession(), f: f, noKeywords: o.noKeywords}, &imapserver.GreetingData{}, nil
		},
		Caps: caps, InsecureAuth: true, Logger: log.New(io.Discard, "", 0), DebugWriter: f.imapWire,
	}
	if o.imapStartTLS {
		iopts.TLSConfig = tlsCfg
	}
	isrv := imapserver.New(iopts)
	var iln net.Listener
	var err error
	switch {
	case o.imapStartTLS:
		iln, err = net.Listen("tcp", "127.0.0.1:0")
	case o.imapPlain:
		iln, err = net.Listen("tcp", "127.0.0.1:0")
	default:
		iln, err = tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	}
	if err != nil {
		t.Fatal(err)
	}
	f.imapPort = iln.Addr().(*net.TCPAddr).Port
	go func() { _ = isrv.Serve(iln) }()
	t.Cleanup(func() { _ = isrv.Close() })

	// SMTP submission.
	ssrv := smtp.NewServer(&smtpBackend{f: f})
	ssrv.Domain = "localhost"
	ssrv.ReadTimeout, ssrv.WriteTimeout = 10*time.Second, 10*time.Second
	if o.noSTARTTLS {
		ssrv.AllowInsecureAuth = true
	} else {
		ssrv.TLSConfig = tlsCfg
	}
	var sln net.Listener
	if o.smtpImplicit {
		ssrv.TLSConfig = tlsCfg
		sln, err = tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	} else {
		sln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	f.smtpPort = sln.Addr().(*net.TCPAddr).Port
	go func() { _ = ssrv.Serve(sln) }()
	t.Cleanup(func() { _ = ssrv.Close() })
	return f
}

func (f *fixture) config() Config {
	return Config{
		SMTPHost: "localhost", SMTPPort: f.smtpPort, IMAPHost: "localhost", IMAPPort: f.imapPort,
		Username: testUser, Password: testPass, Address: testUser, RootCAs: f.ca.pool, AccountID: "acct-test",
	}
}

func (f *fixture) provider() *Provider {
	f.t.Helper()
	p, err := New(f.config())
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) setMode(m providertest.Failure) {
	f.mu.Lock()
	f.mode = m
	f.mu.Unlock()
}

func (f *fixture) getMode() providertest.Failure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mode
}

func (f *fixture) deliveries() []delivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]delivery(nil), f.received...)
}

func (f *fixture) auths() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.authAttempts
}

// client logs a plain imapclient into the in-process IMAP server, for seeding
// and for looking at what the provider left behind.
func (f *fixture) client() *imapclient.Client {
	f.t.Helper()
	conn, err := tls.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.imapPort)), &tls.Config{RootCAs: f.ca.pool, ServerName: "localhost"})
	if err != nil {
		f.t.Fatal(err)
	}
	c := imapclient.New(conn, nil)
	if err := c.Login(testUser, testPass).Wait(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = c.Close() })
	return c
}

// appendRaw stores raw in a mailbox and returns the id the provider gives it.
func (f *fixture) appendRaw(mailbox string, raw []byte, flags []imap.Flag, at time.Time) (id string, data *imap.AppendData) {
	f.t.Helper()
	c := f.client()
	cmd := c.Append(mailbox, int64(len(raw)), &imap.AppendOptions{Flags: flags, Time: at})
	if _, err := cmd.Write(raw); err != nil {
		f.t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		f.t.Fatal(err)
	}
	data, err := cmd.Wait()
	if err != nil {
		f.t.Fatal(err)
	}
	return messageID(mailbox, data.UIDValidity, data.UID), data
}

// count is how many messages a mailbox holds.
func (f *fixture) count(mailbox string) int {
	f.t.Helper()
	c := f.client()
	sd, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		f.t.Fatal(err)
	}
	return int(sd.NumMessages)
}

// ---- IMAP session wrapper ----

type memSession struct {
	imapserver.Session
	f          *fixture
	noKeywords bool
}

func (s *memSession) Login(username, password string) error {
	switch s.f.getMode() {
	case providertest.FailAuth:
		return imapserver.ErrAuthFailed
	case providertest.FailRateLimit:
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeLimit, Text: "rate limited, retry after 7 seconds"}
	}
	return s.Session.Login(username, password)
}

func (s *memSession) Select(name string, o *imap.SelectOptions) (*imap.SelectData, error) {
	sd, err := s.Session.Select(name, o)
	if err == nil && s.noKeywords {
		var keep []imap.Flag
		for _, fl := range sd.PermanentFlags {
			if fl != imap.FlagWildcard {
				keep = append(keep, fl)
			}
		}
		sd.PermanentFlags = keep
	}
	return sd, err
}

// Move delegates to the in-memory session, which implements MOVE; the wrapper
// embeds the Session interface, so the method has to be promoted by hand.
func (s *memSession) Move(w *imapserver.MoveWriter, numSet imap.NumSet, dest string) error {
	return s.Session.(imapserver.SessionMove).Move(w, numSet, dest)
}

func (s *memSession) Append(mailbox string, r imap.LiteralReader, o *imap.AppendOptions) (*imap.AppendData, error) {
	s.f.mu.Lock()
	fail := s.f.sentAppendFails && mailbox == "Sent"
	s.f.mu.Unlock()
	if fail {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "quota"}
	}
	return s.Session.Append(mailbox, r, o)
}

// ---- SMTP backend ----

type smtpBackend struct{ f *fixture }

func (b *smtpBackend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	return &smtpSession{f: b.f, conn: c.Conn()}, nil
}

type smtpSession struct {
	f     *fixture
	conn  net.Conn
	from  string
	rcpts []string
}

func (s *smtpSession) AuthMechanisms() []string { return []string{sasl.Plain} }

func (s *smtpSession) Auth(string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, user, pass string) error {
		s.f.mu.Lock()
		s.f.authAttempts++
		s.f.mu.Unlock()
		if s.f.getMode() == providertest.FailAuth || user != testUser || pass != testPass {
			return smtp.ErrAuthFailed
		}
		return nil
	}), nil
}

func (s *smtpSession) Reset()        { s.from, s.rcpts = "", nil }
func (s *smtpSession) Logout() error { return nil }

func (s *smtpSession) Mail(from string, _ *smtp.MailOptions) error {
	if s.f.getMode() == providertest.FailRateLimit {
		return &smtp.SMTPError{Code: 421, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Rate limited, retry after 7 seconds"}
	}
	s.from = from
	return nil
}

func (s *smtpSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	if s.f.getMode() == providertest.FailSendRejected {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "Sandbox recipients only"}
	}
	s.rcpts = append(s.rcpts, to)
	return nil
}

func (s *smtpSession) Data(r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.f.mu.Lock()
	s.f.received = append(s.f.received, delivery{data: data, from: s.from, rcpts: append([]string(nil), s.rcpts...)})
	s.f.mu.Unlock()
	if s.f.getMode() == providertest.FailSendResponseLost {
		_ = s.conn.Close() // delivered, but the client never hears 250
	}
	return nil
}
