package smtpimap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Credential is what moose stores for one SMTP and IMAP account, sealed with
// the envelope sealer: the servers, the login and the password. The password
// is never logged: String, GoString and every slog value redact it.
type Credential struct {
	SMTPHost string `json:"smtp_host"`
	SMTPPort int    `json:"smtp_port"`
	IMAPHost string `json:"imap_host"`
	IMAPPort int    `json:"imap_port"`
	Username string `json:"username"`
	Password string `json:"password"`
	// IMAPSecurity and SMTPSecurity are SecuritySSL or SecuritySTARTTLS. Empty
	// is what every account stored before these fields had: IMAP over implicit
	// TLS, SMTP over STARTTLS.
	IMAPSecurity string `json:"imap_security,omitempty"`
	SMTPSecurity string `json:"smtp_security,omitempty"`
	// CertSHA256 is the hex SHA-256 of the pinned leaf certificate. Empty means
	// the chain is verified against the trusted roots, as before.
	CertSHA256 string `json:"cert_sha256,omitempty"`
}

// Marshal is the JSON that gets sealed.
func (c Credential) Marshal() ([]byte, error) { return json.Marshal(c) }

// ParseCredential reads an unsealed credential and checks it is complete.
func ParseCredential(b []byte) (Credential, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return Credential{}, errors.New("smtpimap: stored credential is not valid")
	}
	if c.SMTPHost == "" || c.IMAPHost == "" || c.Username == "" || c.Password == "" || c.SMTPPort == 0 || c.IMAPPort == 0 {
		return Credential{}, errors.New("smtpimap: stored credential is incomplete")
	}
	if err := validSecurity(c.IMAPSecurity); err != nil {
		return Credential{}, fmt.Errorf("smtpimap: stored credential: imap: %w", err)
	}
	if err := validSecurity(c.SMTPSecurity); err != nil {
		return Credential{}, fmt.Errorf("smtpimap: stored credential: smtp: %w", err)
	}
	if _, err := normalizePin(c.CertSHA256); err != nil {
		return Credential{}, fmt.Errorf("smtpimap: stored credential: %w", err)
	}
	return c, nil
}

// Config is the provider Config for a mailbox address.
func (c Credential) Config(address, accountID string) Config {
	return Config{
		SMTPHost: c.SMTPHost, SMTPPort: c.SMTPPort, IMAPHost: c.IMAPHost, IMAPPort: c.IMAPPort,
		IMAPSecurity: c.IMAPSecurity, SMTPSecurity: c.SMTPSecurity, CertSHA256: c.CertSHA256,
		Username: c.Username, Password: c.Password, Address: address, AccountID: accountID,
	}
}

// String redacts the password.
func (c Credential) String() string {
	return fmt.Sprintf("smtpimap.Credential{smtp %s:%d, imap %s:%d, user %q, password redacted}", c.SMTPHost, c.SMTPPort, c.IMAPHost, c.IMAPPort, c.Username)
}

// GoString redacts the password for %#v.
func (c Credential) GoString() string { return c.String() }

// Verify proves the configured login works on both servers without sending
// or changing anything: one SMTP STARTTLS and AUTH (then QUIT, before MAIL)
// and one IMAP LOGIN and LIST. A refused login is provider.ErrAuth.
func (p *Provider) Verify(ctx context.Context) error {
	c, done, err := p.smtpAuth(ctx)
	if err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	_ = c.Quit()
	done()
	s, err := p.open(ctx)
	if err != nil {
		return fmt.Errorf("imap: %w", err)
	}
	defer s.close()
	if err := s.load(); err != nil {
		return fmt.Errorf("imap: %w", err)
	}
	return nil
}
