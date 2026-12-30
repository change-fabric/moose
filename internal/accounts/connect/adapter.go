package connect

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
)

// Provider names. They are the {provider} segment of the connect routes and
// match store.ProviderGoogle and store.ProviderMicrosoft.
const (
	ProviderGoogle    = "google"
	ProviderMicrosoft = "microsoft"
)

// ErrorCopy is what the callback page says when a provider answers with an
// error instead of a code. Href and Label add the one action the page offers;
// both empty means the default "Back to accounts".
type ErrorCopy struct {
	Title, Message string
	Href, Label    string
}

// Adapter is one OAuth provider's side of the connect flow: the client it
// authorizes with, how to read the mailbox profile from a fresh token, which
// requested permissions the user left out, and the provider's own wording.
type Adapter interface {
	Name() string
	// Label is the provider's display name on the page and its badge.
	Label() string
	OAuthConfig(services []string) *oauth2.Config
	// ReconnectConfig is OAuthConfig for signing in again to account a. The new
	// refresh token has to cover every service the account already holds.
	ReconnectConfig(a store.Account) *oauth2.Config
	// AuthOptions are the provider-specific authorization request parameters.
	// reconnectAddress is the mailbox being reconnected, empty for a new one.
	AuthOptions(reconnectAddress string) []oauth2.AuthCodeOption
	Profile(ctx context.Context, tok *oauth2.Token) (Profile, error)
	// MissingScopes returns the requested scopes absent from granted. An empty
	// granted list means the provider did not report scopes.
	MissingScopes(granted []string, services []string) []string
	// GrantConfig is the OAuth client for an incremental consent that adds
	// service (store.ServiceCalendar) to the existing account a. It names the
	// scopes to ask for; the redirect URI is the provider's usual callback.
	GrantConfig(service string, a store.Account) (*oauth2.Config, error)
	// GrantOptions are the authorization request parameters of an incremental
	// consent, with the account's address as the sign-in hint.
	GrantOptions(address string) []oauth2.AuthCodeOption
	// Grant returns the scopes to record for a connect: every non-identity scope
	// granted, and the subset that is the mail service's. An empty granted list
	// means the provider did not report scopes and the request is taken as given.
	Grant(granted []string) (all, mail []string)
	// CallbackError words a provider error answer (the error and
	// error_description query parameters).
	CallbackError(code, description string) ErrorCopy
	// Help is the page's "what happens when I connect" paragraph (HTML-safe text).
	Help() string
}

// Registry holds adapters by name, in registration order.
type Registry struct {
	byName map[string]Adapter
}

// NewRegistry returns a registry holding the given adapters.
func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{byName: map[string]Adapter{}}
	for _, a := range adapters {
		r.Register(a)
	}
	return r
}

// Register adds or replaces an adapter under its name.
func (r *Registry) Register(a Adapter) { r.byName[a.Name()] = a }

// Get returns the adapter registered under name.
func (r *Registry) Get(name string) (Adapter, error) {
	a, ok := r.byName[name]
	if !ok {
		return nil, fmt.Errorf("connect: no adapter for provider %q", name)
	}
	return a, nil
}

// Names lists the registered provider names, sorted.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.byName))
	for n := range r.byName {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// GoogleAdapter connects Gmail mailboxes.
type GoogleAdapter struct {
	Config    *oauth2.Config
	ProfileFn ProfileFunc
	// calendar, when set, makes one sign-in ask for mail and calendar together.
	// The callback hands the sign-in to it when the account turns out to have no
	// Gmail or the owner unticked mail.
	calendar *GoogleCalendarAdapter
}

// NewGoogleAdapter wraps a Google web client (see GoogleConfig) and a profile lookup.
func NewGoogleAdapter(cfg *oauth2.Config, profile ProfileFunc) *GoogleAdapter {
	return &GoogleAdapter{Config: cfg, ProfileFn: profile}
}

// Name implements Adapter.
func (g *GoogleAdapter) Name() string { return ProviderGoogle }

// Label implements Adapter.
func (g *GoogleAdapter) Label() string { return "Google" }

// OAuthConfig implements Adapter: the mail scopes, and the calendar scopes with
// them when calendar is on. services is ignored.
func (g *GoogleAdapter) OAuthConfig([]string) *oauth2.Config {
	if g.calendar == nil {
		return g.Config
	}
	c := *g.Config
	c.Scopes = scopes.Union(g.Config.Scopes, scopes.Required(ProviderGoogle, store.ServiceCalendar, ""))
	return &c
}

// ReconnectConfig implements Adapter: what the account holds. An account that
// has calendar asks for it again, because a grant revoked at Google is not
// carried over by include_granted_scopes (AuthOptions).
func (g *GoogleAdapter) ReconnectConfig(a store.Account) *oauth2.Config {
	if _, ok := a.Services[store.ServiceCalendar]; ok {
		return g.OAuthConfig(nil)
	}
	return g.Config
}

// calendarFor returns the calendar-only adapter when granted covers calendar in
// full, and nil when it does not or calendar is off.
func (g *GoogleAdapter) calendarFor(granted []string) *GoogleCalendarAdapter {
	if g.calendar == nil || len(scopes.Missing(ProviderGoogle, store.ServiceCalendar, "", granted)) > 0 {
		return nil
	}
	return g.calendar
}

// AuthOptions implements Adapter: offline access with a forced consent screen,
// so a refresh token always comes back. include_granted_scopes keeps a
// reconnect's new refresh token covering any service (calendar) the account was
// granted since, which a mail-only request would otherwise drop.
func (g *GoogleAdapter) AuthOptions(reconnectAddress string) []oauth2.AuthCodeOption {
	opts := []oauth2.AuthCodeOption{
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("include_granted_scopes", "true"),
	}
	if reconnectAddress != "" {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", reconnectAddress))
	}
	return opts
}

// Profile implements Adapter.
func (g *GoogleAdapter) Profile(ctx context.Context, tok *oauth2.Token) (Profile, error) {
	return g.ProfileFn(ctx, g.Config.TokenSource(ctx, tok))
}

// MissingScopes implements Adapter. Google omits scope only when it equals
// what was requested, so an empty granted list is complete.
func (g *GoogleAdapter) MissingScopes(granted []string, _ []string) []string {
	if len(granted) == 0 {
		return nil
	}
	have := map[string]bool{}
	for _, sc := range granted {
		have[sc] = true
	}
	var missing []string
	for _, want := range []string{ScopeReadonly, ScopeCompose} {
		if !have[want] {
			missing = append(missing, strings.TrimPrefix(want, "https://www.googleapis.com/auth/"))
		}
	}
	return missing
}

// Grant implements Adapter: the two Gmail scopes, which MissingScopes has
// already required, and any calendar scope granted with them.
func (g *GoogleAdapter) Grant(granted []string) (all, mail []string) {
	mail = []string{ScopeReadonly, ScopeCompose}
	if g.calendar == nil {
		return mail, mail
	}
	return scopes.Union(mail, scopes.Of(ProviderGoogle, store.ServiceCalendar, granted)), mail
}

// GrantConfig implements Adapter: the same web client asking for the service's
// scopes (calendar.events and calendar.readonly). Google adds them to what the
// account already granted through include_granted_scopes (GrantOptions), so
// only the new scopes are named.
func (g *GoogleAdapter) GrantConfig(service string, _ store.Account) (*oauth2.Config, error) {
	req := scopes.Required(ProviderGoogle, service, "")
	if len(req) == 0 {
		return nil, fmt.Errorf("connect: google has no %q service to grant", service)
	}
	c := *g.Config
	c.Scopes = req
	return &c, nil
}

// GrantOptions implements Adapter: incremental consent. include_granted_scopes
// folds the new scopes into the account's existing grant, offline access with a
// forced consent screen returns a refresh token, and login_hint steers the
// sign-in to the account being granted.
func (g *GoogleAdapter) GrantOptions(address string) []oauth2.AuthCodeOption {
	opts := []oauth2.AuthCodeOption{
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("include_granted_scopes", "true"),
	}
	if address != "" {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", address))
	}
	return opts
}

// CallbackError implements Adapter.
func (g *GoogleAdapter) CallbackError(code, _ string) ErrorCopy {
	return ErrorCopy{Title: "Google did not connect the account", Message: "Google answered: " + code + ". Nothing was saved."}
}

// Help implements Adapter.
func (g *GoogleAdapter) Help() string {
	if g.calendar != nil {
		return "Google asks for mail and calendar together. Untick what you do not want moose to use. An account with no Gmail connects for its calendar. If Google says moose already has some access, its list may show only what is new: press Continue."
	}
	return "Google asks for permission to read mail and manage drafts."
}
