package smtpimap

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
)

func TestCredentialRoundTripAndRedaction(t *testing.T) {
	c := Credential{SMTPHost: "s.example", SMTPPort: 587, IMAPHost: "i.example", IMAPPort: 993, Username: "u", Password: "hunter2"}
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseCredential(b)
	if err != nil || got != c {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	for _, s := range []string{c.String(), c.GoString(), fmt.Sprintf("%v", c), fmt.Sprintf("%#v", c)} {
		if strings.Contains(s, "hunter2") {
			t.Errorf("password leaked: %s", s)
		}
	}
	cfg := c.Config("a@example.com", "acct")
	if cfg.Address != "a@example.com" || cfg.AccountID != "acct" || cfg.Password != "hunter2" {
		t.Errorf("config = %+v", cfg)
	}
	for _, bad := range []string{"", "{", `{"smtp_host":"x"}`} {
		if _, err := ParseCredential([]byte(bad)); err == nil {
			t.Errorf("ParseCredential(%q) accepted", bad)
		}
	}
}

func TestVerifyChecksBothServersWithoutSending(t *testing.T) {
	f := newFixture(t)
	if err := f.provider().Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(f.deliveries()); n != 0 {
		t.Fatalf("verify delivered %d messages", n)
	}
	f.setMode(providertest.FailAuth)
	if err := f.provider().Verify(context.Background()); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("verify with a refused login = %v, want ErrAuth", err)
	}
	g := newFixture(t, func(o *fixtureOpts) { o.noSTARTTLS = true })
	if err := g.provider().Verify(context.Background()); !errors.Is(err, ErrStartTLSRequired) {
		t.Fatalf("verify without STARTTLS = %v, want ErrStartTLSRequired", err)
	}
}

func TestVerifyReportsAnUnreachableIMAPServer(t *testing.T) {
	f := newFixture(t)
	cfg := f.config()
	cfg.IMAPPort = 1
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Verify(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "imap: ") {
		t.Fatalf("verify with no IMAP server = %v, want an imap: error", err)
	}
}
