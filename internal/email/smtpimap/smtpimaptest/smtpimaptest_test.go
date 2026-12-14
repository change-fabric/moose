package smtpimaptest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/smtpimap"
)

func newServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(map[string]string{"alice@qa.test": "pw-a", "bob@qa.test": "pw-b"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func raw(t *testing.T, to string) []byte {
	t.Helper()
	b, err := mailmsg.Build(mailmsg.Message{From: "alice@qa.test", To: []string{to}, Subject: "hello bob", Body: "hi"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSubmittedMailLandsInTheRecipientsInbox(t *testing.T) {
	s := newServer(t)
	alice, err := smtpimap.New(s.Config("alice@qa.test"))
	if err != nil {
		t.Fatal(err)
	}
	if err := alice.Verify(context.Background()); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if _, err := alice.SendDraft(context.Background(), raw(t, "bob@qa.test"), ""); err != nil {
		t.Fatalf("send: %v", err)
	}
	if n, err := s.Inbox("bob@qa.test"); err != nil || n != 1 {
		t.Fatalf("bob inbox = %d, %v; want 1", n, err)
	}
	if n, _ := s.Inbox("alice@qa.test"); n != 0 {
		t.Fatalf("alice inbox = %d; want 0", n)
	}
	if _, err := s.Inbox("nobody@qa.test"); err == nil {
		t.Fatal("unknown mailbox answered")
	}
}

func TestOtherRecipientsAreRefused(t *testing.T) {
	s := newServer(t)
	alice, _ := smtpimap.New(s.Config("alice@qa.test"))
	_, err := alice.SendDraft(context.Background(), raw(t, "carol@elsewhere.example"), "")
	if !errors.Is(err, provider.ErrSendRejected) {
		t.Fatalf("send to a stranger = %v, want ErrSendRejected", err)
	}
}

func TestWrongPasswordIsAnAuthError(t *testing.T) {
	s := newServer(t)
	cfg := s.Config("alice@qa.test")
	cfg.Password = "wrong"
	p, _ := smtpimap.New(cfg)
	if err := p.Verify(context.Background()); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("verify = %v, want ErrAuth", err)
	}
}

func TestDialRefusesANonLoopbackAddress(t *testing.T) {
	if _, err := Dial(context.Background(), "tcp", "192.0.2.1:587"); err == nil {
		t.Fatal("dialed a non-loopback address")
	}
	if _, err := Dial(context.Background(), "tcp", "no-port"); err == nil {
		t.Fatal("dialed an address with no port")
	}
}

func TestSelfSignedStartTLSNeedsThePin(t *testing.T) {
	s, err := NewWithOptions(map[string]string{"alice@qa.test": "pw-a"}, Options{IMAPStartTLS: true, SelfSigned: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	cfg := s.Config("alice@qa.test")
	if p, _ := smtpimap.New(cfg); p.Verify(context.Background()) == nil {
		t.Fatal("a self-signed leaf verified without a pin")
	}
	cfg.CertSHA256 = s.Fingerprint
	p, err := smtpimap.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(context.Background()); err != nil {
		t.Fatalf("verify with the pin: %v", err)
	}
}
