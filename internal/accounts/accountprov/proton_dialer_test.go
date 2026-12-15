package accountprov_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// TestTailnetDialerUsedForProtonOnly: with ProtonDialer set, a proton account
// dials through it and an smtpimap account on the same Source dials directly.
func TestTailnetDialerUsedForProtonOnly(t *testing.T) {
	f := newSMTPFixture(t)
	ctx := context.Background()
	var calls atomic.Int32
	f.src.ProtonDialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		calls.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}

	smtp, err := f.src.Provider(ctx, f.acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := smtp.ListMailboxes(ctx); err != nil {
		t.Fatalf("smtpimap list: %v", err)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("smtpimap account used the proton dialer %d times", n)
	}

	a := f.store(t, "acc_proton", "bob@qa.test", f.mail.Credential("bob@qa.test"))
	a.Provider = store.ProviderProton
	pr, err := f.src.Provider(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pr.ListMailboxes(ctx); err != nil {
		t.Fatalf("proton list: %v", err)
	}
	if calls.Load() == 0 {
		t.Fatal("proton account did not dial through ProtonDialer")
	}
}
