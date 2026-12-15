package connect

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/smtpimap"
)

// ProviderSMTPIMAP is the {provider} name of the SMTP and IMAP provider. It
// matches store.ProviderSMTPIMAP.
const ProviderSMTPIMAP = store.ProviderSMTPIMAP

// SMTPIMAPPath is the credential connect form's route. The form carries a
// password, so this is the only route that accepts one: no MCP tool and no
// REST call takes it.
const SMTPIMAPPath = Prefix + "smtpimap/connect"

// ConnectKindCredentials marks a catalog entry that connects with a form
// instead of an OAuth redirect.
const ConnectKindCredentials = "credentials"

// ConnectKindPinned marks a catalog entry that connects with a form that also
// has the owner confirm the server certificate fingerprint (Proton Bridge).
const ConnectKindPinned = "credentials_pinned"

// SMTPIMAPDeps turns the SMTP and IMAP provider on (Deps.SMTPIMAP non-nil).
type SMTPIMAPDeps struct {
	// AllowedHost reports whether a host may be named for SMTP or IMAP
	// (email.smtpimap.allowed_hosts). A host it refuses is never dialed.
	AllowedHost func(host string) bool
	// RootCAs are the trusted roots for the verification login; nil means the
	// system pool. Tests pass their own CA.
	RootCAs *x509.CertPool
	// Dialer opens the TCP connection for the verification login; nil dials directly.
	Dialer func(ctx context.Context, network, addr string) (net.Conn, error)
	// VerifyTimeout bounds the verification login. Zero means 30 seconds.
	VerifyTimeout time.Duration
}

// smtpimapAdapter registers the provider in the Registry so the catalog, the
// account rows and the labels treat it like any other. It has no OAuth side:
// the OAuth routes refuse it (Credential) and every OAuth method is inert.
type smtpimapAdapter struct{}

// Credential marks an adapter that connects by form, not by OAuth redirect.
func (smtpimapAdapter) Credential() {}

func (smtpimapAdapter) Name() string  { return ProviderSMTPIMAP }
func (smtpimapAdapter) Label() string { return "Other mail (SMTP and IMAP)" }
func (smtpimapAdapter) Help() string {
	return "Connect any mailbox that offers SMTP submission with STARTTLS and IMAP over TLS. moose verifies the login on both servers before it saves anything, and keeps the password sealed."
}
func (smtpimapAdapter) OAuthConfig([]string) *oauth2.Config          { return &oauth2.Config{} }
func (smtpimapAdapter) ReconnectConfig(store.Account) *oauth2.Config { return &oauth2.Config{} }
func (smtpimapAdapter) AuthOptions(string) []oauth2.AuthCodeOption   { return nil }
func (smtpimapAdapter) Profile(context.Context, *oauth2.Token) (Profile, error) {
	return Profile{}, errors.New("connect: smtpimap has no OAuth profile")
}
func (smtpimapAdapter) MissingScopes([]string, []string) []string { return nil }
func (smtpimapAdapter) GrantConfig(string, store.Account) (*oauth2.Config, error) {
	return nil, errors.New("connect: smtpimap has no services to grant")
}
func (smtpimapAdapter) GrantOptions(string) []oauth2.AuthCodeOption { return nil }
func (smtpimapAdapter) Grant([]string) (all, mail []string)         { return nil, nil }
func (smtpimapAdapter) CallbackError(code, _ string) ErrorCopy {
	return ErrorCopy{Title: "Not available", Message: "This provider connects with a form. Nothing was saved."}
}

// isCredential reports whether name is registered and connects by form.
func (r *Registry) isCredential(name string) bool {
	a, err := r.Get(name)
	if err != nil {
		return false
	}
	_, ok := a.(interface{ Credential() })
	return ok
}

const maxSMTPIMAPForm = 16 << 10

// smtpimapForm is what the connect form posted, checked.
type smtpimapForm struct {
	address string
	cred    smtpimap.Credential
}

// hostOK reports whether h is a bare host name or address: no scheme, port,
// path, whitespace or credentials.
func hostOK(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.':
		default:
			return false
		}
	}
	return !strings.HasPrefix(h, ".") && !strings.HasPrefix(h, "-")
}

func portOf(v string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	return n, err == nil && n >= 1 && n <= 65535
}

// readSMTPIMAPForm checks the posted fields. The message names the field, never
// its value, and never the password.
func readSMTPIMAPForm(r *http.Request) (smtpimapForm, string) {
	f := smtpimapForm{}
	addr, err := mail.ParseAddress(strings.TrimSpace(r.PostFormValue("address")))
	if err != nil || addr.Address == "" || addr.Name != "" && addr.Name != addr.Address {
		return f, "Enter the mailbox address, like name@example.com."
	}
	f.address = addr.Address
	f.cred.SMTPHost = strings.ToLower(strings.TrimSpace(r.PostFormValue("smtp_host")))
	f.cred.IMAPHost = strings.ToLower(strings.TrimSpace(r.PostFormValue("imap_host")))
	if !hostOK(f.cred.SMTPHost) {
		return f, "Enter the SMTP server as a host name only, like smtp.example.com."
	}
	if !hostOK(f.cred.IMAPHost) {
		return f, "Enter the IMAP server as a host name only, like imap.example.com."
	}
	var ok bool
	if f.cred.SMTPPort, ok = portOf(r.PostFormValue("smtp_port")); !ok {
		return f, "The SMTP port must be a number from 1 to 65535 (587 is usual)."
	}
	if f.cred.IMAPPort, ok = portOf(r.PostFormValue("imap_port")); !ok {
		return f, "The IMAP port must be a number from 1 to 65535 (993 is usual)."
	}
	f.cred.Username = strings.TrimSpace(r.PostFormValue("username"))
	if f.cred.Username == "" || len(f.cred.Username) > 320 {
		return f, "Enter the login name for the mail servers."
	}
	f.cred.Password = r.PostFormValue("password")
	if f.cred.Password == "" || len(f.cred.Password) > 1024 {
		return f, "Enter the password for the mail servers."
	}
	return f, ""
}

// connectSMTPIMAP is POST /connect/smtpimap/connect. It checks the hosts
// against the allowlist before any network call, proves the login with one SMTP
// STARTTLS and AUTH and one IMAP LOGIN and LIST, and only then seals and stores
// the credential. Connecting the same address again replaces the credential.
func (s *Server) connectSMTPIMAP(w http.ResponseWriter, r *http.Request) {
	// The limit goes first: ownerPost parses the form to read the CSRF field.
	r.Body = http.MaxBytesReader(w, r.Body, maxSMTPIMAPForm)
	owner, ok := s.ownerPost(w, r)
	if !ok {
		return
	}
	cfg := s.d.SMTPIMAP
	if cfg == nil || !s.adapters.isCredential(ProviderSMTPIMAP) {
		s.fail(w, http.StatusNotFound, "Provider not available", "That account provider is not available on this moose.")
		return
	}
	f, msg := readSMTPIMAPForm(r)
	if msg != "" {
		s.fail(w, http.StatusBadRequest, "Check the form", msg)
		return
	}
	for _, h := range []string{f.cred.SMTPHost, f.cred.IMAPHost} {
		if cfg.AllowedHost == nil || !cfg.AllowedHost(h) {
			s.d.Log.Warn("connect: smtpimap host refused", "host", h)
			s.fail(w, http.StatusForbidden, "Mail server not allowed", h+" is not an allowed mail server on this moose. Nothing was contacted and nothing was saved.")
			return
		}
	}
	pc := f.cred.Config(f.address, "")
	pc.RootCAs, pc.Dialer = cfg.RootCAs, cfg.Dialer
	prov, err := smtpimap.New(pc)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "Check the form", "The mailbox address or servers could not be used. Nothing was saved.")
		return
	}
	timeout := cfg.VerifyTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	vctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if err := prov.Verify(vctx); err != nil {
		s.d.Log.Warn("connect: smtpimap verify failed", "smtp_host", f.cred.SMTPHost, "imap_host", f.cred.IMAPHost, "err", err.Error())
		status, title, text := http.StatusBadGateway, "Could not log in", "moose could not reach and log in to the mail servers. Check the host names, ports and that the server offers STARTTLS on the SMTP port and TLS on the IMAP port. Nothing was saved."
		switch {
		case errors.Is(err, provider.ErrAuth):
			status, text = http.StatusUnauthorized, "The mail server refused the login name or password. Nothing was saved."
		case errors.Is(err, smtpimap.ErrStartTLSRequired):
			text = "The SMTP server does not offer STARTTLS, so moose will not send a password to it. Nothing was saved."
		}
		s.fail(w, status, title, text)
		return
	}
	blob, err := f.cred.Marshal()
	if err != nil {
		s.internal(w, "marshal smtpimap credential", errors.New("marshal failed"))
		return
	}
	acct, err := s.saveAccount(r.Context(), owner, smtpimapAdapter{}, store.ConnectState{}, Profile{Address: f.address, Caps: prov.Capabilities()}, string(blob), nil, nil)
	if err != nil {
		s.internal(w, "save smtpimap account", err)
		return
	}
	http.Redirect(w, r, PagePath+"?connected="+url.QueryEscape(acct.ID), http.StatusSeeOther)
}
