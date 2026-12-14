package smtpimap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/provider"
)

// selfSigned is a leaf no CA vouches for, the shape of a Bridge certificate.
func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "bridge.invalid"},
		DNSNames: []string{"bridge.invalid"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestIMAPStartTLS(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapStartTLS = true })
	cfg := f.config()
	cfg.IMAPSecurity = SecuritySTARTTLS
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListMailboxes(ctx); err != nil {
		t.Fatalf("ListMailboxes over STARTTLS: %v", err)
	}
	// The default (ssl) against the same plain listener must not work.
	if _, err := f.provider().ListMailboxes(ctx); err == nil {
		t.Fatal("implicit TLS against a STARTTLS port succeeded")
	}
}

func TestIMAPStartTLSRequired(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	cfg := f.config()
	cfg.IMAPSecurity = SecuritySTARTTLS
	p, _ := New(cfg)
	if _, err := p.ListMailboxes(ctx); !errors.Is(err, ErrIMAPStartTLSRequired) {
		t.Fatalf("err = %v, want ErrIMAPStartTLSRequired", err)
	}
	if strings.Contains(f.imapWire.String(), "LOGIN") {
		t.Fatalf("LOGIN was sent before STARTTLS:\n%s", f.imapWire.String())
	}
}

func TestSMTPImplicitTLS(t *testing.T) {
	f := newFixture(t, func(o *fixtureOpts) { o.smtpImplicit = true })
	cfg := f.config()
	cfg.SMTPSecurity = SecuritySSL
	p, _ := New(cfg)
	if _, err := p.SendDraft(ctx, approved(t, "s", "b"), ""); err != nil {
		t.Fatalf("SendDraft over implicit TLS: %v", err)
	}
	if n := len(f.deliveries()); n != 1 {
		t.Fatalf("delivered %d messages, want 1", n)
	}
	// STARTTLS (the default) against an implicit TLS port must not work.
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if _, err := f.provider().SendDraft(short, approved(t, "s", "b"), ""); err == nil {
		t.Fatal("STARTTLS against an implicit TLS port succeeded")
	}
}

func selfSignedFixture(t *testing.T) (*fixture, string) {
	cert := selfSigned(t)
	f := newFixture(t, func(o *fixtureOpts) { o.serverCert = &cert })
	return f, Fingerprint(cert.Certificate[0])
}

func TestPinnedCertificateAccepted(t *testing.T) {
	f, fp := selfSignedFixture(t)
	cfg := f.config()
	cfg.CertSHA256 = strings.ToUpper(fp) // case does not matter
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(ctx); err != nil {
		t.Fatalf("Verify with the right pin: %v", err)
	}
	if _, err := p.SendDraft(ctx, approved(t, "s", "b"), ""); err != nil {
		t.Fatalf("SendDraft with the right pin: %v", err)
	}
}

func TestWrongPinRefused(t *testing.T) {
	f, _ := selfSignedFixture(t)
	other := Fingerprint(selfSigned(t).Certificate[0])
	cfg := f.config()
	cfg.CertSHA256 = other
	p, _ := New(cfg)
	if _, err := p.ListMailboxes(ctx); !errors.Is(err, ErrCertificateChanged) {
		t.Fatalf("IMAP err = %v, want ErrCertificateChanged", err)
	}
	if _, err := p.SendDraft(ctx, approved(t, "s", "b"), ""); !errors.Is(err, ErrCertificateChanged) {
		t.Fatalf("SMTP err = %v, want ErrCertificateChanged", err)
	}
	if n := f.auths(); n != 0 {
		t.Fatalf("AUTH attempted %d times against a wrong pin", n)
	}
	// A pin on a certificate the CA did sign must not make a different one pass either.
	g := newFixture(t)
	cfg = g.config()
	cfg.CertSHA256 = other
	p, _ = New(cfg)
	if _, err := p.ListMailboxes(ctx); !errors.Is(err, ErrCertificateChanged) {
		t.Fatalf("CA-signed leaf with a wrong pin: err = %v", err)
	}
}

func TestNoPinSelfSignedRefused(t *testing.T) {
	f, _ := selfSignedFixture(t)
	p := f.provider()
	if _, err := p.ListMailboxes(ctx); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("IMAP err = %v, want a certificate failure", err)
	}
	if _, err := p.SendDraft(ctx, approved(t, "s", "b"), ""); err == nil || errors.Is(err, provider.ErrAuth) {
		t.Fatalf("SMTP err = %v, want a certificate failure", err)
	}
	if f.auths() != 0 {
		t.Fatal("AUTH attempted over an unverified connection")
	}
}

func TestProbeReturnsFingerprint(t *testing.T) {
	cert := selfSigned(t)
	want := Fingerprint(cert.Certificate[0])
	for name, opt := range map[string]struct {
		o   func(*fixtureOpts)
		sec string
	}{
		"ssl":      {func(o *fixtureOpts) { o.serverCert = &cert }, ""},
		"starttls": {func(o *fixtureOpts) { o.serverCert = &cert; o.imapStartTLS = true }, SecuritySTARTTLS},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, opt.o)
			cfg := f.config()
			cfg.IMAPSecurity = opt.sec
			cfg.CertSHA256 = strings.Repeat("ab", 32) // ignored by Probe
			got, err := Probe(context.Background(), cfg)
			if err != nil || got != want {
				t.Fatalf("Probe = %q, %v; want %q", got, err, want)
			}
			if f.auths() != 0 || strings.Contains(f.imapWire.String(), "LOGIN") {
				t.Fatal("Probe sent a credential")
			}
		})
	}
	if _, err := Probe(ctx, Config{IMAPHost: "x", IMAPPort: 0}); err == nil {
		t.Fatal("Probe accepted no port")
	}
}

func TestOldCredentialDecodes(t *testing.T) {
	old := `{"smtp_host":"s.example","smtp_port":587,"imap_host":"i.example","imap_port":993,"username":"u","password":"p"}`
	c, err := ParseCredential([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	if c.IMAPSecurity != "" || c.SMTPSecurity != "" || c.CertSHA256 != "" {
		t.Fatalf("old credential gained settings: %+v", c)
	}
	cfg := c.Config("a@example.com", "acct")
	if cfg.imapSecurity() != SecuritySSL || cfg.smtpSecurity() != SecuritySTARTTLS {
		t.Fatalf("defaults = %s / %s", cfg.imapSecurity(), cfg.smtpSecurity())
	}
	b, _ := c.Marshal()
	if strings.Contains(string(b), "security") || strings.Contains(string(b), "cert_sha256") {
		t.Fatalf("an old credential re-seals with new keys: %s", b)
	}
	for _, bad := range []string{`"imap_security":"tls"`, `"cert_sha256":"zz"`} {
		if _, err := ParseCredential([]byte(strings.Replace(old, `"password":"p"`, `"password":"p",`+bad, 1))); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	nc := Credential{SMTPHost: "s", SMTPPort: 465, IMAPHost: "i", IMAPPort: 143, Username: "u", Password: "p",
		IMAPSecurity: SecuritySTARTTLS, SMTPSecurity: SecuritySSL, CertSHA256: strings.Repeat("0a", 32)}
	nb, _ := nc.Marshal()
	if got, err := ParseCredential(nb); err != nil || got != nc {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
}
