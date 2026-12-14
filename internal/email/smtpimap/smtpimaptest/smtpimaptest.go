// Package smtpimaptest runs an in-process SMTP submission server (STARTTLS,
// AUTH PLAIN) and an IMAPS server on loopback, for tests and the web fixture
// that need a real mail dialogue with no network. Mail submitted by one known
// user lands in the INBOX of every known recipient; any other recipient is
// refused 550 5.7.1, the same policy as the QA mail host. It is never built
// into a release binary.
package smtpimaptest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/change-fabric/moose/internal/email/smtpimap"
)

// Host is the name both servers answer to; their certificate is issued for it.
const Host = "localhost"

// Server is the pair of servers. Close stops them.
type Server struct {
	// Roots trusts the certificate the servers present.
	Roots    *x509.CertPool
	SMTPPort int
	IMAPPort int
	// Fingerprint is the hex SHA-256 of the leaf the servers present, the value
	// a Credential pins.
	Fingerprint string

	opts  Options
	users map[string]string // lower-cased address to password
	mem   *imapmemserver.Server
	imapU map[string]*imapmemserver.User

	mu      sync.Mutex
	closers []func()
}

// Options changes how the servers present themselves. The zero value is what
// New gives: IMAPS, and a leaf issued by a CA that Roots trusts.
type Options struct {
	// IMAPStartTLS serves IMAP in the clear on its port and upgrades on
	// STARTTLS, as Proton Mail Bridge does, instead of implicit TLS.
	IMAPStartTLS bool
	// SelfSigned presents a self-signed leaf that Roots does not trust, so a
	// connection works only when the leaf is pinned by Fingerprint.
	SelfSigned bool
}

// New starts the servers with one mailbox per address in users (address to
// password). The mailboxes are INBOX, Sent, Drafts and Trash.
func New(users map[string]string) (*Server, error) { return NewWithOptions(users, Options{}) }

// NewWithOptions is New with Options.
func NewWithOptions(users map[string]string, opts Options) (*Server, error) {
	s := &Server{opts: opts, users: map[string]string{}, mem: imapmemserver.New(), imapU: map[string]*imapmemserver.User{}}
	for a, pw := range users {
		a = strings.ToLower(a)
		s.users[a] = pw
		u := imapmemserver.NewUser(a, pw)
		for _, name := range []string{"INBOX", "Sent", "Drafts", "Trash"} {
			if err := u.Create(name, nil); err != nil {
				return nil, err
			}
		}
		s.mem.AddUser(u)
		s.imapU[a] = u
	}
	cert, pool, err := issue(opts.SelfSigned)
	if err != nil {
		return nil, err
	}
	s.Roots = pool
	s.Fingerprint = smtpimap.Fingerprint(cert.Certificate[0])
	tlsCfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}

	iopts := &imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return s.mem.NewSession(), &imapserver.GreetingData{}, nil
		},
		Caps:         imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}, imap.CapMove: {}},
		InsecureAuth: true, Logger: log.New(io.Discard, "", 0),
	}
	var iln net.Listener
	if opts.IMAPStartTLS {
		iopts.TLSConfig = tlsCfg
		iln, err = net.Listen("tcp", "127.0.0.1:0")
	} else {
		iln, err = tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	}
	if err != nil {
		return nil, err
	}
	isrv := imapserver.New(iopts)
	s.IMAPPort = iln.Addr().(*net.TCPAddr).Port
	go func() { _ = isrv.Serve(iln) }()
	s.closers = append(s.closers, func() { _ = isrv.Close() })

	ssrv := smtp.NewServer(&backend{s: s})
	ssrv.Domain = Host
	ssrv.TLSConfig = tlsCfg
	ssrv.ReadTimeout, ssrv.WriteTimeout = 15*time.Second, 15*time.Second
	sln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.Close()
		return nil, err
	}
	s.SMTPPort = sln.Addr().(*net.TCPAddr).Port
	go func() { _ = ssrv.Serve(sln) }()
	s.closers = append(s.closers, func() { _ = ssrv.Close() })
	return s, nil
}

// Close stops both servers.
func (s *Server) Close() {
	s.mu.Lock()
	cs := s.closers
	s.closers = nil
	s.mu.Unlock()
	for _, c := range cs {
		c()
	}
}

// Credential is the login for address, as a connect form would post it.
func (s *Server) Credential(address string) smtpimap.Credential {
	a := strings.ToLower(address)
	c := smtpimap.Credential{SMTPHost: Host, SMTPPort: s.SMTPPort, IMAPHost: Host, IMAPPort: s.IMAPPort, Username: a, Password: s.users[a]}
	if s.opts.IMAPStartTLS {
		c.IMAPSecurity = smtpimap.SecuritySTARTTLS
	}
	return c
}

// Config is a provider Config for address, trusting the server's certificate.
func (s *Server) Config(address string) smtpimap.Config {
	c := s.Credential(address).Config(address, "")
	c.RootCAs = s.Roots
	return c
}

// Dial opens TCP to a loopback address only, so nothing seeded here can reach
// a real mail server.
func Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("smtpimaptest: cannot resolve %q", host)
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return nil, fmt.Errorf("smtpimaptest: %q is not loopback; refusing to dial it", host)
		}
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	return d.DialContext(ctx, network, addr)
}

// Inbox is how many messages the address's INBOX holds.
func (s *Server) Inbox(address string) (int, error) {
	if s.imapU[strings.ToLower(address)] == nil {
		return 0, errors.New("smtpimaptest: unknown mailbox")
	}
	sess := s.mem.NewSession()
	if err := sess.Login(strings.ToLower(address), s.users[strings.ToLower(address)]); err != nil {
		return 0, err
	}
	sd, err := sess.Select("INBOX", &imap.SelectOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	return int(sd.NumMessages), nil
}

// ---- SMTP ----

type backend struct{ s *Server }

func (b *backend) NewSession(*smtp.Conn) (smtp.Session, error) { return &session{s: b.s}, nil }

type session struct {
	s     *Server
	user  string
	rcpts []string
}

func (x *session) AuthMechanisms() []string { return []string{sasl.Plain} }

func (x *session) Auth(string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, user, pass string) error {
		u := strings.ToLower(user)
		if want, ok := x.s.users[u]; !ok || want != pass {
			return smtp.ErrAuthFailed
		}
		x.user = u
		return nil
	}), nil
}

func (x *session) Reset()        { x.rcpts = nil }
func (x *session) Logout() error { return nil }

func (x *session) Mail(string, *smtp.MailOptions) error {
	if x.user == "" {
		return smtp.ErrAuthRequired
	}
	return nil
}

func (x *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	if _, ok := x.s.imapU[strings.ToLower(to)]; !ok {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "Sandbox recipients only"}
	}
	x.rcpts = append(x.rcpts, strings.ToLower(to))
	return nil
}

type literal struct{ *bytes.Reader }

func (l literal) Size() int64 { return int64(l.Reader.Len()) }

func (x *session) Data(r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	for _, to := range x.rcpts {
		lit := literal{bytes.NewReader(raw)}
		if _, err := x.s.imapU[to].Append("INBOX", lit, &imap.AppendOptions{Time: time.Now()}); err != nil {
			return err
		}
	}
	return nil
}

// ---- certificate ----

func issue(selfSigned bool) (tls.Certificate, *x509.CertPool, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	caTpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "smtpimaptest CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	ca, _ := x509.ParseCertificate(caDER)
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: Host}, DNSNames: []string{Host},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	parent, signer := ca, caKey
	if selfSigned {
		parent, signer = tpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &key.PublicKey, signer)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool, nil
}
