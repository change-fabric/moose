package accountprov_test

import (
	"context"
	"errors"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/proton"
	"github.com/change-fabric/moose/internal/email/provider"
)

// TestProtonAccountBuildsANoDraftProvider: a proton account opens its sealed
// smtpimap credential and gets the proton provider, which reports NoDraft and
// reads over IMAP like smtpimap.
func TestProtonAccountBuildsANoDraftProvider(t *testing.T) {
	f := newSMTPFixture(t)
	ctx := context.Background()
	a := f.store(t, "acc_proton", "bob@qa.test", f.mail.Credential("bob@qa.test"))
	a.Provider = store.ProviderProton
	p, err := f.src.Provider(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(*proton.Provider); !ok || !p.Capabilities().NoDraft {
		t.Fatalf("provider = %T %+v, want *proton.Provider with NoDraft", p, p.Capabilities())
	}
	if _, err := p.ListMailboxes(ctx); err != nil {
		t.Fatalf("list mailboxes over IMAP: %v", err)
	}
}

// TestProtonAccountWithoutCredentialIsAnAuthError: a proton account with no
// sealed credential needs reconnecting, like smtpimap.
func TestProtonAccountWithoutCredentialIsAnAuthError(t *testing.T) {
	f := newSMTPFixture(t)
	a := f.acct
	a.Provider, a.RefreshToken = store.ProviderProton, nil
	if _, err := f.src.Provider(context.Background(), a); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
}
