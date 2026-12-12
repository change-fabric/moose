package connect

import (
	"context"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// The SMTP and IMAP adapter exists for the catalog and labels only: every
// OAuth method is inert, and the registry reports it as form-connected.
func TestSMTPIMAPAdapterHasNoOAuthSide(t *testing.T) {
	a := smtpimapAdapter{}
	if a.Name() != store.ProviderSMTPIMAP || a.Label() == "" || a.Help() == "" {
		t.Fatalf("adapter identity = %q %q", a.Name(), a.Label())
	}
	if a.OAuthConfig(nil).ClientID != "" || a.ReconnectConfig(store.Account{}).ClientID != "" || a.AuthOptions("x") != nil || a.GrantOptions("x") != nil {
		t.Error("an OAuth method returned something")
	}
	if _, err := a.Profile(context.Background(), nil); err == nil {
		t.Error("Profile succeeded")
	}
	if _, err := a.GrantConfig(store.ServiceCalendar, store.Account{}); err == nil {
		t.Error("GrantConfig succeeded")
	}
	if m := a.MissingScopes([]string{"x"}, nil); m != nil {
		t.Errorf("MissingScopes = %v", m)
	}
	if all, mail := a.Grant(nil); all != nil || mail != nil {
		t.Error("Grant returned scopes")
	}
	if ec := a.CallbackError("access_denied", ""); ec.Title == "" || ec.Message == "" {
		t.Errorf("CallbackError = %+v", ec)
	}
	r := NewRegistry(a)
	if !r.isCredential(ProviderSMTPIMAP) || r.isCredential(ProviderGoogle) || r.isCredential("nope") {
		t.Error("isCredential is wrong")
	}
	if got := providerLabel(NewRegistry(), ProviderSMTPIMAP); got != a.Label() {
		t.Errorf("label with the provider off = %q", got)
	}
	if problemFor("invalid_grant", "X", true) == problemText("invalid_grant", "X") || problemFor("provider_error", "X", true) != problemText("provider_error", "X") || problemFor("", "X", true) != "" {
		t.Error("problemFor does not tell form-connected accounts to connect again")
	}
}
