// Package smtpimap is the third mailbox provider: mail is sent by SMTP
// submission and read, searched and drafted over IMAP, against any server that
// offers STARTTLS submission and IMAPS. It implements provider.Provider and
// deliberately not provider.NativeSender: SendDraft submits the approved bytes
// exactly (minus the Bcc header, which never goes on the wire), so the send
// guarantee is byte-exact like Gmail's.
//
// Every connection is made per call and closed after it; the package keeps no
// state beyond its Config. TLS is always verified (hostname and chain, TLS 1.2
// or newer), STARTTLS is required before AUTH, and a server that does not offer
// it is refused before any credential is sent.
package smtpimap

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/change-fabric/moose/internal/email/provider"
)

// ErrStartTLSRequired means the SMTP server did not advertise STARTTLS, so
// moose refused to authenticate. It is returned before any AUTH command.
var ErrStartTLSRequired = errors.New("smtpimap: SMTP server does not offer STARTTLS; refusing to authenticate in the clear")

// ErrIMAPStartTLSRequired means the IMAP server refused STARTTLS on an account
// set to starttls, so moose refused to log in. It is returned before LOGIN.
var ErrIMAPStartTLSRequired = errors.New("smtpimap: IMAP server does not offer STARTTLS; refusing to log in in the clear")

// ErrCertificateChanged means the server presented a certificate other than the
// pinned one. The owner must reconnect and confirm the new fingerprint; moose
// never accepts it on its own.
var ErrCertificateChanged = errors.New("smtpimap: certificate_changed: the server certificate does not match the pinned fingerprint")

// Security says how a connection is protected.
const (
	// SecuritySSL is implicit TLS: the handshake is the first thing on the wire.
	SecuritySSL = "ssl"
	// SecuritySTARTTLS upgrades a plain connection before any credential.
	SecuritySTARTTLS = "starttls"
)

func validSecurity(s string) error {
	if s != "" && s != SecuritySSL && s != SecuritySTARTTLS {
		return fmt.Errorf("security must be %q or %q", SecuritySSL, SecuritySTARTTLS)
	}
	return nil
}

// normalizePin lower-cases a hex SHA-256 and drops colons and spaces. Empty is
// no pin.
func normalizePin(s string) (string, error) {
	s = strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(s))
	if s == "" {
		return "", nil
	}
	if b, err := hex.DecodeString(s); err != nil || len(b) != sha256.Size {
		return "", errors.New("CertSHA256 must be 64 hex characters")
	}
	return s, nil
}

// Fingerprint is the hex SHA-256 of a DER certificate.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// defaultOpTimeout bounds one call when its context has no deadline.
const defaultOpTimeout = 2 * time.Minute

// Config is one SMTP and IMAP account.
type Config struct {
	SMTPHost string
	SMTPPort int
	IMAPHost string
	IMAPPort int
	Username string
	Password string
	// MatchHeadersLocally matches From, To and Subject searches against
	// fetched envelopes, for a server (Proton Bridge) too slow to SEARCH them.
	MatchHeadersLocally bool
	// Address is the mailbox address: the envelope sender of every send.
	Address string
	// IMAPSecurity and SMTPSecurity are SecuritySSL or SecuritySTARTTLS; empty
	// is IMAP ssl and SMTP starttls.
	IMAPSecurity string
	SMTPSecurity string
	// CertSHA256 pins the server's leaf certificate (hex SHA-256). When set it
	// replaces chain and hostname verification for the connection; a different
	// certificate is refused with ErrCertificateChanged.
	CertSHA256 string
	// RootCAs are the trusted roots; nil means the system pool.
	RootCAs *x509.CertPool
	// Dialer opens the TCP connection (TLS is layered on top by the package).
	// Nil dials directly with a 15 second timeout.
	Dialer func(ctx context.Context, network, addr string) (net.Conn, error)
	// AccountID names the account in the one log line a failed Sent copy
	// writes. It is never a secret.
	AccountID string
}

// Provider is one connected SMTP and IMAP account.
type Provider struct {
	cfg Config
}

var _ provider.Provider = (*Provider)(nil)

// New validates cfg and returns the provider. It does not connect.
func New(cfg Config) (*Provider, error) {
	switch {
	case cfg.SMTPHost == "" || cfg.IMAPHost == "":
		return nil, errors.New("smtpimap: SMTPHost and IMAPHost are required")
	case cfg.SMTPPort < 1 || cfg.SMTPPort > 65535 || cfg.IMAPPort < 1 || cfg.IMAPPort > 65535:
		return nil, errors.New("smtpimap: SMTPPort and IMAPPort must be 1 to 65535")
	case cfg.Username == "" || cfg.Password == "":
		return nil, errors.New("smtpimap: Username and Password are required")
	}
	a, err := mail.ParseAddress(cfg.Address)
	if err != nil {
		return nil, fmt.Errorf("smtpimap: Address: %w", err)
	}
	cfg.Address = a.Address
	if err := validSecurity(cfg.IMAPSecurity); err != nil {
		return nil, fmt.Errorf("smtpimap: IMAPSecurity: %w", err)
	}
	if err := validSecurity(cfg.SMTPSecurity); err != nil {
		return nil, fmt.Errorf("smtpimap: SMTPSecurity: %w", err)
	}
	if cfg.CertSHA256, err = normalizePin(cfg.CertSHA256); err != nil {
		return nil, fmt.Errorf("smtpimap: %w", err)
	}
	return &Provider{cfg: cfg}, nil
}

// tlsConfig is the one TLS policy for both protocols.
func (p *Provider) tlsConfig(host string) *tls.Config {
	c := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: p.cfg.RootCAs}
	if p.cfg.CertSHA256 != "" {
		pinLeaf(c, p.cfg.CertSHA256)
	}
	return c
}

// pinLeaf swaps chain verification for a check of the leaf's SHA-256 against
// pin. Go can skip its own verification only through InsecureSkipVerify, so it
// is set here and nowhere else, and VerifyPeerCertificate always runs in its
// place: a connection whose leaf is not the pinned one never completes.
func pinLeaf(c *tls.Config, pin string) {
	c.InsecureSkipVerify = true
	c.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return ErrCertificateChanged
		}
		if subtle.ConstantTimeCompare([]byte(Fingerprint(raw[0])), []byte(pin)) != 1 {
			return ErrCertificateChanged
		}
		return nil
	}
}

func (c Config) imapSecurity() string {
	if c.IMAPSecurity == "" {
		return SecuritySSL
	}
	return c.IMAPSecurity
}

func (c Config) smtpSecurity() string {
	if c.SMTPSecurity == "" {
		return SecuritySTARTTLS
	}
	return c.SMTPSecurity
}

// dial opens a TCP connection with a deadline from ctx. The returned release
// func must be called when the connection is done; cancelling ctx closes it.
func (p *Provider) dial(ctx context.Context, host string, port int) (net.Conn, func(), error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dial := p.cfg.Dialer
	if dial == nil {
		d := &net.Dialer{Timeout: 15 * time.Second}
		dial = d.DialContext
	}
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("smtpimap: dial %s: %w", addr, err)
	}
	deadline := time.Now().Add(defaultOpTimeout)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	return conn, func() { stop() }, nil
}

// Probe connects to the IMAP server over its configured security, completes the
// TLS handshake without trusting or verifying the certificate, and returns the
// leaf's hex SHA-256 so the owner can confirm it before it is pinned. Nothing
// is sent after the handshake and no credential is read, so an untrusted
// server learns nothing. Any CertSHA256 in cfg is ignored.
func Probe(ctx context.Context, cfg Config) (string, error) {
	cfg.CertSHA256 = ""
	if err := validSecurity(cfg.IMAPSecurity); err != nil {
		return "", fmt.Errorf("smtpimap: IMAPSecurity: %w", err)
	}
	if cfg.IMAPHost == "" || cfg.IMAPPort < 1 || cfg.IMAPPort > 65535 {
		return "", errors.New("smtpimap: IMAPHost and IMAPPort are required")
	}
	p := &Provider{cfg: cfg}
	conn, release, err := p.dial(ctx, cfg.IMAPHost, cfg.IMAPPort)
	if err != nil {
		return "", err
	}
	defer release()
	var fp string
	tc := &tls.Config{ServerName: cfg.IMAPHost, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("smtpimap: server presented no certificate")
			}
			fp = Fingerprint(raw[0])
			return nil
		}}
	if cfg.imapSecurity() == SecuritySTARTTLS {
		c, err := imapclient.NewStartTLS(conn, &imapclient.Options{TLSConfig: tc})
		if err != nil {
			return "", mapStartTLS(err)
		}
		_ = c.Close()
	} else {
		t := tls.Client(conn, tc)
		defer t.Close()
		if err := t.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return "", fmt.Errorf("smtpimap: imaps tls: %w", err)
		}
	}
	return fp, nil
}
