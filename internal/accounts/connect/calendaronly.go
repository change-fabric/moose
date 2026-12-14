package connect

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/calendar/google"
)

// ProviderGoogleCalendar names the calendar-only Google connect path. It is a
// picker entry and a start route only: the account it stores is a Google one,
// and Google's own callback finishes the flow (the redirect URI Google has on
// file), switching to this adapter by the state it started.
const ProviderGoogleCalendar = "google-calendar"

// State ids for the Google calendar-only entry.
const StateGoogle403 = "google_403"

// accountProviderNamer is implemented by an adapter whose stored accounts
// belong to another provider's name than its own route name.
type accountProviderNamer interface{ AccountProvider() string }

// calendarOnly marks an adapter that asks for calendar scopes alone and never
// reads a mailbox.
type calendarOnly interface{ CalendarOnly() bool }

// providerOf is the provider name an adapter's accounts are stored under.
func providerOf(ad Adapter) string {
	if n, ok := ad.(accountProviderNamer); ok {
		return n.AccountProvider()
	}
	return ad.Name()
}

func isCalendarOnly(ad Adapter) bool {
	c, ok := ad.(calendarOnly)
	return ok && c.CalendarOnly()
}

// hasMail reports whether the account holds a mail grant.
func hasMail(a store.Account) bool {
	_, ok := a.Services[store.ServiceMail]
	return ok
}

// GoogleCalendarAdapter connects a Google account for its calendar only: the
// calendar.events and calendar.readonly scopes, no Gmail scope and no Gmail
// call. The account's identity is its primary calendar id.
type GoogleCalendarAdapter struct{ *GoogleAdapter }

// NewGoogleCalendarAdapter wraps a Google web client (see GoogleConfig) and an
// identity lookup (see CalendarProfile).
func NewGoogleCalendarAdapter(cfg *oauth2.Config, profile ProfileFunc) *GoogleCalendarAdapter {
	c := *cfg
	c.Scopes = scopes.Required(scopes.Google, scopes.Calendar, "")
	return &GoogleCalendarAdapter{NewGoogleAdapter(&c, profile)}
}

// CalendarProfile is the production identity lookup for a calendar-only
// account: the primary calendar's id, lowercased, is both the address and the
// ProviderUID. It makes no Gmail call.
func CalendarProfile() ProfileFunc {
	return func(ctx context.Context, ts oauth2.TokenSource) (Profile, error) {
		id, err := google.New(ts).PrimaryAddress(ctx)
		if err != nil {
			return Profile{}, err
		}
		id = strings.ToLower(strings.TrimSpace(id))
		return Profile{Address: id, ProviderUID: id}, nil
	}
}

// Name implements Adapter.
func (g *GoogleCalendarAdapter) Name() string { return ProviderGoogleCalendar }

// AccountProvider is the provider the stored account carries.
func (g *GoogleCalendarAdapter) AccountProvider() string { return ProviderGoogle }

// CalendarOnly marks the adapter.
func (g *GoogleCalendarAdapter) CalendarOnly() bool { return true }

// Label implements Adapter.
func (g *GoogleCalendarAdapter) Label() string { return "Google calendar" }

// ReconnectConfig implements Adapter.
func (g *GoogleCalendarAdapter) ReconnectConfig(store.Account) *oauth2.Config { return g.Config }

// AuthOptions implements Adapter. It does not ask Google to fold in earlier
// grants: this entry is for an account with no mail, and a mail scope has no
// place in its token.
func (g *GoogleCalendarAdapter) AuthOptions(reconnectAddress string) []oauth2.AuthCodeOption {
	opts := []oauth2.AuthCodeOption{oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent")}
	if reconnectAddress != "" {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", reconnectAddress))
	}
	return opts
}

// MissingScopes implements Adapter: both calendar scopes are required.
func (g *GoogleCalendarAdapter) MissingScopes(granted []string, _ []string) []string {
	if len(granted) == 0 {
		return nil
	}
	return scopes.Missing(scopes.Google, scopes.Calendar, "", granted)
}

// Grant implements Adapter: the calendar scopes, and no mail scope.
func (g *GoogleCalendarAdapter) Grant(granted []string) (all, mail []string) {
	if len(granted) == 0 {
		return scopes.Required(scopes.Google, scopes.Calendar, ""), nil
	}
	return scopes.Of(scopes.Google, scopes.Calendar, granted), nil
}

// GrantConfig implements Adapter: there is no further service to add.
func (g *GoogleCalendarAdapter) GrantConfig(string, store.Account) (*oauth2.Config, error) {
	return nil, fmt.Errorf("connect: a calendar-only connect has no service to grant")
}

// CallbackError implements Adapter. A hard Google 403 never comes back here (it
// stays on Google's page); a declined or refused consent does.
func (g *GoogleCalendarAdapter) CallbackError(code, _ string) ErrorCopy {
	if code == "access_denied" {
		return ErrorCopy{Title: "Google did not connect the calendar",
			Message: "Google said access was denied, either because the permissions were declined or because Google blocks this app for that account. Nothing was saved. If Google showed a 403 page, ask the owner to check the OAuth consent screen: publishing status, test users and any Google Workspace restriction on third-party apps."}
	}
	return ErrorCopy{Title: "Google did not connect the calendar", Message: "Google answered: " + code + ". Nothing was saved."}
}

// Help implements Adapter.
func (g *GoogleCalendarAdapter) Help() string {
	return "Google asks for permission to read and manage calendar events. moose never asks for mail on this path."
}
