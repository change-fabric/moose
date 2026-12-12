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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"strconv"
	"time"

	"github.com/change-fabric/moose/internal/email/provider"
)

// ErrStartTLSRequired means the SMTP server did not advertise STARTTLS, so
// moose refused to authenticate. It is returned before any AUTH command.
var ErrStartTLSRequired = errors.New("smtpimap: SMTP server does not offer STARTTLS; refusing to authenticate in the clear")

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
	// Address is the mailbox address: the envelope sender of every send.
	Address string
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
	return &Provider{cfg: cfg}, nil
}

// tlsConfig is the one TLS policy for both protocols.
func (p *Provider) tlsConfig(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: p.cfg.RootCAs}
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
