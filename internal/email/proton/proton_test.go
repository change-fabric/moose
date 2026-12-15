package proton_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/change-fabric/moose/internal/email/proton"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/smtpimap"
)

// TestProtonProviderHasNoDrafts: NoDraft is reported, every draft call is
// unsupported_for_provider without dialing anything, and the provider is a
// RawSubmitter, not a NativeSender.
func TestProtonProviderHasNoDrafts(t *testing.T) {
	dialed := false
	p, err := proton.New(smtpimap.Config{SMTPHost: "127.0.0.1", SMTPPort: 1, IMAPHost: "127.0.0.1", IMAPPort: 1, Username: "u", Password: "p", Address: "me@proton.test",
		Dialer: func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, errors.New("no network")
		}})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Capabilities().NoDraft || p.Capabilities().NativeDraftSend {
		t.Fatalf("capabilities = %+v", p.Capabilities())
	}
	var pp provider.Provider = p
	if _, ok := pp.(provider.RawSubmitter); !ok {
		t.Fatal("proton is not a RawSubmitter")
	}
	if _, ok := pp.(provider.NativeSender); ok {
		t.Fatal("proton must not be a NativeSender")
	}
	ctx := context.Background()
	_, e1 := p.CreateDraft(ctx, provider.DraftInput{Raw: []byte("x")})
	_, e2 := p.UpdateDraft(ctx, "d", provider.DraftInput{Raw: []byte("x")})
	_, e3 := p.GetDraftRaw(ctx, "d")
	e4 := p.DeleteDraft(ctx, "d")
	for i, err := range []error{e1, e2, e3, e4} {
		if !errors.Is(err, provider.ErrUnsupported) {
			t.Errorf("draft call %d: err = %v, want ErrUnsupported", i, err)
		}
	}
	if dialed {
		t.Error("a draft call dialed the server")
	}
	// SendDraft is the draft path: it must refuse, not send.
	if _, err := p.SendDraft(ctx, []byte("x"), ""); !errors.Is(err, provider.ErrUnsupported) || dialed {
		t.Errorf("SendDraft: err = %v, dialed = %v; want ErrUnsupported without a dial", err, dialed)
	}
}
