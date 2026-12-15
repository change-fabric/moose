package main

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/change-fabric/moose/internal/config"
	"github.com/change-fabric/moose/internal/tailnetdial"
)

type recordDialer struct{ addrs []string }

func (r *recordDialer) Dial(_ context.Context, _, addr string) (net.Conn, error) {
	r.addrs = append(r.addrs, addr)
	return nil, errors.New("fake")
}

func gw() config.EmailProton {
	return config.EmailProton{IMAPHost: "gw", IMAPPort: "1143", SMTPHost: "gw", SMTPPort: "1025"}
}

// TestProtonDialerOffByDefault: with email.proton.tailnet off, no dialer is
// built and AWS config is not loaded.
func TestProtonDialerOffByDefault(t *testing.T) {
	d, err := buildProtonDialer(config.EmailProton{}, func() (aws.Config, error) {
		t.Fatal("aws config loaded with tailnet off")
		return aws.Config{}, nil
	})
	if d != nil || err != nil {
		t.Fatalf("d=%v err=%v", d != nil, err)
	}
	if w, err := buildConnect(context.Background(), devConfig(t), quiet, noAWS); err != nil || w.providers.ProtonDialer != nil {
		t.Fatalf("default wiring has a proton dialer: %v", err)
	}
}

// TestProtonDialerNeedsParamsAndEndpoints: misconfiguration fails at startup.
func TestProtonDialerNeedsParamsAndEndpoints(t *testing.T) {
	ok := func() (aws.Config, error) { return aws.Config{}, nil }
	p := gw()
	p.Tailnet = true
	if _, err := buildProtonDialer(p, ok); err == nil {
		t.Fatal("no SSM parameter names accepted")
	}
	p.TailnetIDParam, p.TailnetSecretParam = "/x/id", "/x/secret"
	if _, err := buildProtonDialer(config.EmailProton{Tailnet: true, TailnetIDParam: "a", TailnetSecretParam: "b"}, ok); err == nil {
		t.Fatal("no gateway endpoints accepted")
	}
	if d, err := buildProtonDialer(p, ok); err != nil || d == nil {
		t.Fatalf("valid config: %v", err)
	}
}

// TestWireSetsProtonDialerOnlyWhenTailnetOn: buildConnect installs the tailnet
// dialer on the provider source for proton only when email.proton.tailnet is on,
// and never on the generic smtpimap test seam.
func TestWireSetsProtonDialerOnlyWhenTailnetOn(t *testing.T) {
	cfg := devConfig(t)
	cfg.Email.Proton = gw()
	cfg.Email.Proton.Tailnet = true
	cfg.Email.Proton.TailnetIDParam, cfg.Email.Proton.TailnetSecretParam = "/x/id", "/x/secret"
	w, err := buildConnect(context.Background(), cfg, quiet, func(context.Context) (aws.Config, error) { return aws.Config{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	if w.providers.ProtonDialer == nil || w.providers.SMTPIMAPDialer != nil {
		t.Fatalf("proton dialer set=%v, smtpimap dialer set=%v", w.providers.ProtonDialer != nil, w.providers.SMTPIMAPDialer != nil)
	}
}

// TestProtonDialerRefusesOtherEndpoints: the tailnet identity reaches only the
// two configured gateway endpoints.
func TestProtonDialerRefusesOtherEndpoints(t *testing.T) {
	rec := &recordDialer{}
	d, err := gatewayOnly(gw(), rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"gw:1143", "gw:1025"} {
		d(context.Background(), "tcp", addr)
	}
	if len(rec.addrs) != 2 {
		t.Fatalf("allowed endpoints dialed %v", rec.addrs)
	}
	for _, addr := range []string{"gw:22", "other:1143", "100.64.0.1:1143"} {
		if _, err := d(context.Background(), "tcp", addr); !errors.Is(err, tailnetdial.ErrTailnetUnavailable) {
			t.Fatalf("%s: err = %v, want refusal", addr, err)
		}
	}
	if len(rec.addrs) != 2 {
		t.Fatalf("a refused endpoint reached the dialer: %v", rec.addrs)
	}
}
