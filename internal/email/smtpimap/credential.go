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
	return c, nil
}

// Config is the provider Config for a mailbox address.
func (c Credential) Config(address, accountID string) Config {
	return Config{
		SMTPHost: c.SMTPHost, SMTPPort: c.SMTPPort, IMAPHost: c.IMAPHost, IMAPPort: c.IMAPPort,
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
