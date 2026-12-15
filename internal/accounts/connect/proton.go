package connect

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/proton"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/smtpimap"
)

// ProviderProton is the {provider} name of Proton Mail (through Bridge). It
// matches store.ProviderProton.
const ProviderProton = store.ProviderProton

// protonAdapter registers Proton in the Registry while email.proton.enabled is
// on, so its picker row is active and its accounts are labelled. It connects
// by form like smtpimap (the OAuth routes refuse it), through ProtonPath.
type protonAdapter struct{ smtpimapAdapter }

func (protonAdapter) Name() string  { return ProviderProton }
func (protonAdapter) Label() string { return "Proton Mail" }
func (protonAdapter) Help() string {
	return "Proton Mail through Proton Mail Bridge. Enter the Bridge username and the Bridge password (not your Proton password). moose shows the Bridge certificate fingerprint for you to confirm, then checks the login and keeps the password sealed. Bridge keeps no drafts for moose, so a send is requested with the message itself and the approved bytes are submitted as they are."
}

// ProtonPath is the Proton connect form's route. Like SMTPIMAPPath it takes a
// password, so no MCP tool and no REST call does.
const ProtonPath = Prefix + "proton/connect"

// ProtonDeps is where Proton Bridge is reached, from deployment config
// (email.proton.*), never from the form. Deps.ProtonConnect non-nil, with
// Deps.Proton on, turns POST /connect/proton/connect on.
type ProtonDeps struct {
	IMAPHost, SMTPHost         string
	IMAPPort, SMTPPort         int
	IMAPSecurity, SMTPSecurity string // smtpimap.SecuritySSL or SecuritySTARTTLS
	// RootCAs are the trusted roots when no pin is set; nil means the system
	// pool. The connect form always pins, so this matters only to tests.
	RootCAs *x509.CertPool
	// Dialer opens TCP (the tailnet dialer in production); nil dials directly.
	// Only the two endpoints above are ever dialed through it.
	Dialer func(ctx context.Context, network, addr string) (net.Conn, error)
	// VerifyTimeout bounds the probe and the verification login. Zero means 30 seconds.
	VerifyTimeout time.Duration
}

func (p *ProtonDeps) Validate() error {
	for _, h := range []string{p.IMAPHost, p.SMTPHost} {
		if !hostOK(h) {
			return errors.New("connect: email.proton needs bare imap_host and smtp_host names")
		}
	}
	for _, n := range []int{p.IMAPPort, p.SMTPPort} {
		if n < 1 || n > 65535 {
			return errors.New("connect: email.proton needs imap_port and smtp_port from 1 to 65535")
		}
	}
	for _, s := range []string{p.IMAPSecurity, p.SMTPSecurity} {
		if s != smtpimap.SecuritySSL && s != smtpimap.SecuritySTARTTLS {
			return errors.New("connect: email.proton security must be ssl or starttls")
		}
	}
	return nil
}

// AllowedDial returns the dialer the Proton connect path uses: the configured
// Dialer, limited to the IMAP and SMTP endpoints named in config. Any other
// address is refused before the base dialer is called.
func (p *ProtonDeps) AllowedDial() func(ctx context.Context, network, addr string) (net.Conn, error) {
	allowed := map[string]bool{
		net.JoinHostPort(p.IMAPHost, strconv.Itoa(p.IMAPPort)): true,
		net.JoinHostPort(p.SMTPHost, strconv.Itoa(p.SMTPPort)): true,
	}
	base := p.Dialer
	if base == nil {
		base = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !allowed[addr] {
			return nil, fmt.Errorf("connect: proton: %s is not a configured Bridge endpoint", addr)
		}
		return base(ctx, network, addr)
	}
}

// config is the smtpimap Config for a login: endpoints from deployment config.
func (p *ProtonDeps) config(username, password, pin string) smtpimap.Config {
	return smtpimap.Config{
		SMTPHost: p.SMTPHost, SMTPPort: p.SMTPPort, IMAPHost: p.IMAPHost, IMAPPort: p.IMAPPort,
		SMTPSecurity: p.SMTPSecurity, IMAPSecurity: p.IMAPSecurity, CertSHA256: pin,
		Username: username, Password: password, Address: username,
		RootCAs: p.RootCAs, Dialer: p.AllowedDial(),
	}
}

// protonLogin is what the form posted: only the Bridge login and, on the
// second step, the fingerprint the owner confirmed. Any other field is ignored.
type protonLogin struct{ username, password, pin string }

func readProtonForm(r *http.Request) (protonLogin, string) {
	f := protonLogin{username: strings.TrimSpace(r.PostFormValue("username")), password: r.PostFormValue("password")}
	if a, err := mail.ParseAddress(f.username); err != nil || a.Address != f.username || len(f.username) > 320 {
		return f, "Enter the Bridge username, which is your Proton address like name@proton.me."
	}
	if f.password == "" || len(f.password) > 1024 {
		return f, "Enter the Bridge password shown in Proton Mail Bridge."
	}
	if raw := r.PostFormValue("pin"); raw != "" {
		pin, ok := normalizeFingerprint(raw)
		if !ok {
			return f, "The certificate fingerprint must be 64 hexadecimal characters."
		}
		f.pin = pin
	}
	return f, ""
}

func normalizeFingerprint(s string) (string, bool) {
	s = strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(s))
	if len(s) != 64 {
		return "", false
	}
	for _, c := range s {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return "", false
		}
	}
	return s, true
}

// connectProton is POST /connect/proton/connect, in two steps on one route.
// Without a pin it only probes: it completes the TLS handshake with the
// configured Bridge gateway and answers {"fingerprint": hex} as JSON, storing
// nothing and sending no credential. With the pin the owner confirmed it logs
// in on both servers pinned to that certificate and only then seals and stores
// the credential. The servers, ports and security are the deployment's.
func (s *Server) connectProton(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSMTPIMAPForm)
	owner, ok := s.ownerPost(w, r)
	if !ok {
		return
	}
	cfg := s.d.ProtonConnect
	if cfg == nil || !s.adapters.isCredential(ProviderProton) {
		s.fail(w, http.StatusNotFound, "Provider not available", "That account provider is not available on this moose.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	probeOnly := r.PostFormValue("pin") == ""
	f, msg := readProtonForm(r)
	if msg != "" {
		if probeOnly {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
			return
		}
		s.fail(w, http.StatusBadRequest, "Check the form", msg)
		return
	}
	timeout := cfg.VerifyTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	pc := cfg.config(f.username, f.password, f.pin)
	if probeOnly {
		fp, err := smtpimap.Probe(ctx, pc)
		if err != nil {
			s.d.Log.Warn("connect: proton probe failed", "err", err.Error())
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "moose could not reach Proton Mail Bridge to read its certificate. Check that Bridge is running and signed in. Nothing was saved."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"fingerprint": fp})
		return
	}
	prov, err := proton.New(pc)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "Check the form", "The Bridge username could not be used. Nothing was saved.")
		return
	}
	if err := prov.Verify(ctx); err != nil {
		s.d.Log.Warn("connect: proton verify failed", "err", err.Error())
		status, title, text := http.StatusBadGateway, "Could not log in", "moose could not reach and log in to Proton Mail Bridge. Check that Bridge is running and signed in. Nothing was saved."
		switch {
		case errors.Is(err, smtpimap.ErrCertificateChanged):
			status, title, text = http.StatusConflict, "Certificate changed", "Bridge presented a different certificate than the fingerprint you confirmed. Start again and check the new fingerprint. Nothing was saved."
		case errors.Is(err, provider.ErrAuth):
			status, text = http.StatusUnauthorized, "Bridge refused the username or Bridge password. Use the password Bridge shows for this account, not your Proton password. Nothing was saved."
		}
		s.fail(w, status, title, text)
		return
	}
	cred := smtpimap.Credential{
		SMTPHost: cfg.SMTPHost, SMTPPort: cfg.SMTPPort, IMAPHost: cfg.IMAPHost, IMAPPort: cfg.IMAPPort,
		IMAPSecurity: cfg.IMAPSecurity, SMTPSecurity: cfg.SMTPSecurity, CertSHA256: f.pin,
		Username: f.username, Password: f.password,
	}
	blob, err := cred.Marshal()
	if err != nil {
		s.internal(w, "marshal proton credential", errors.New("marshal failed"))
		return
	}
	acct, err := s.saveAccount(r.Context(), owner, protonAdapter{}, store.ConnectState{}, Profile{Address: f.username, Caps: prov.Capabilities()}, string(blob), nil, nil)
	if err != nil {
		s.internal(w, "save proton account", err)
		return
	}
	http.Redirect(w, r, PagePath+"?connected="+url.QueryEscape(acct.ID), http.StatusSeeOther)
}
