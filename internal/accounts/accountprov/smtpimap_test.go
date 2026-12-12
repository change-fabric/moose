package accountprov_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/accountprov"
	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/smtpimap/smtpimaptest"
)

type smtpFixture struct {
	src  *accountprov.Source
	st   store.Store
	seal envelope.Sealer
	mail *smtpimaptest.Server
	acct store.Account
}

func newSMTPFixture(t *testing.T) *smtpFixture {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	seal, err := envelope.NewLocal([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	mail, err := smtpimaptest.New(map[string]string{"alice@qa.test": "alice-pw", "bob@qa.test": "bob-pw"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mail.Close)
	f := &smtpFixture{st: st, seal: seal, mail: mail}
	f.acct = f.store(t, "acc_smtp", "alice@qa.test", mail.Credential("alice@qa.test"))
	f.src = &accountprov.Source{Store: st, Seal: seal, SMTPIMAPRootCAs: mail.Roots}
	return f
}

func (f *smtpFixture) store(t *testing.T, id, address string, cred interface{ Marshal() ([]byte, error) }) store.Account {
	t.Helper()
	blob, err := cred.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := f.seal.Seal(context.Background(), blob, envelope.Context{Owner: "pat", AccountID: id})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	a := store.Account{Owner: "pat", ID: id, Provider: store.ProviderSMTPIMAP, ProviderUID: address, Address: address,
		Nickname: id, Status: store.StatusOK, HourlyCap: 10, RefreshToken: sealed, Created: now, Updated: now}
	if err := f.st.CreateAccount(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSMTPIMAPAccountBuildsAProviderFromItsSealedCredential(t *testing.T) {
	f := newSMTPFixture(t)
	ctx := context.Background()
	p, err := f.src.Provider(ctx, f.acct)
	if err != nil {
		t.Fatal(err)
	}
	boxes, err := p.ListMailboxes(ctx)
	if err != nil {
		t.Fatalf("list mailboxes over IMAP: %v", err)
	}
	var inbox bool
	for _, b := range boxes {
		inbox = inbox || strings.EqualFold(b.Name, "INBOX")
	}
	if !inbox {
		t.Errorf("mailboxes = %+v, want INBOX", boxes)
	}
	if _, native := p.(provider.NativeSender); native {
		t.Error("smtpimap must send the approved bytes, not a native draft")
	}
}

func TestSMTPIMAPCredentialRotationIsPickedUpAtOnce(t *testing.T) {
	f := newSMTPFixture(t)
	ctx := context.Background()
	// The caller holds a stale copy with an old password; the owner has since
	// connected the address again, which stored a new credential and version.
	old := f.mail.Credential("alice@qa.test")
	old.Password = "old-password"
	blob, _ := old.Marshal()
	stale := f.acct
	stale.RefreshToken, _ = f.seal.Seal(ctx, blob, envelope.Context{Owner: "pat", AccountID: stale.ID})
	cur, err := f.st.GetAccount(ctx, "pat", stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	good, _ := f.mail.Credential("alice@qa.test").Marshal()
	sealed, _ := f.seal.Seal(ctx, good, envelope.Context{Owner: "pat", AccountID: stale.ID})
	if err := f.st.SetAccountCredential(ctx, "pat", stale.ID, sealed, cur.Version); err != nil {
		t.Fatal(err)
	}
	p, err := f.src.Provider(ctx, stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListMailboxes(ctx); err != nil {
		t.Fatalf("list used the stale password instead of the stored one: %v", err)
	}
}

func TestSMTPIMAPBadCredentialsAreAuthErrors(t *testing.T) {
	f := newSMTPFixture(t)
	ctx := context.Background()
	wrong := f.mail.Credential("alice@qa.test")
	wrong.Password = "nope"
	a := f.store(t, "acc_wrong", "alice2@qa.test", wrong)
	p, err := f.src.Provider(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListMailboxes(ctx); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("list with a refused password = %v, want ErrAuth", err)
	}

	// A blob that is not a credential is an auth error, not a panic.
	sealed, _ := f.seal.Seal(ctx, []byte(`{"smtp_host":"x"}`), envelope.Context{Owner: "pat", AccountID: "acc_junk"})
	junk := a
	junk.ID, junk.RefreshToken = "acc_junk", sealed
	if _, err := (&accountprov.Source{Store: f.st, Seal: f.seal}).Provider(ctx, junk); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("incomplete credential = %v, want ErrAuth", err)
	}
	// A disconnected account holds no credential.
	gone := a
	gone.ID, gone.RefreshToken = "acc_gone", nil
	if _, err := f.src.Provider(ctx, gone); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("no credential = %v, want ErrAuth", err)
	}
}

func TestSMTPIMAPHasNoCalendar(t *testing.T) {
	f := newSMTPFixture(t)
	_, err := f.src.CalendarProvider(context.Background(), f.acct)
	if err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Fatalf("CalendarProvider = %v, want the unsupported provider error", err)
	}
}
