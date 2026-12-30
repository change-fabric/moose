package connect

import (
	"context"
	"fmt"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/calendar/google"
)

// ProviderGoogleCalendar names the calendar-only Google connect path. The picker
// does not list it: the Google sign-in switches to it when the account has no
// Gmail or mail was unticked, and a calendar-only account reconnects through it.
// The account it stores is a Google one, and Google's own callback finishes the
// flow (the redirect URI Google has on file).
const ProviderGoogleCalendar = "google-calendar"

// Why a Google sign-in ended up calendar-only, carried to the page's banner.
// noMailDeclined says only that no mail permission came back: the owner may have
// unticked it, or Google may have left it out for an account with no Gmail.
const (
	noMailNoGmail  = "no_gmail"
	noMailDeclined = "declined"
)

// accountProviderNamer is implemented by an adapter whose stored accounts
// belong to another provider's name than its own route name.
type accountProviderNamer interface{ AccountProvider() string }

// calendarOnly marks an adapter that asks for calendar scopes alone and never
// reads a mailbox.
type calendarOnly interface{ CalendarOnly() bool }

// A Google sign-in that asked for calendar and came back without it, carried to
// the page's banner: never given, or taken from an account that had it.
const (
	noCalendarGiven = "1"
	noCalendarLost  = "lost"
)

// calendarBefore reports whether a sign-in to p asked for calendar, and whether
// the account it lands on holds calendar now. A reconnect asks only for what the
// account holds.
func (s *Server) calendarBefore(ctx context.Context, owner string, ad Adapter, st store.ConnectState, p Profile) (asked, held bool, err error) {
	if !asksCalendar(ad) {
		return false, false, nil
	}
	accts, err := s.d.Store.ListAccounts(ctx, owner)
	if err != nil {
		return false, false, err
	}
	for _, a := range store.Connected(accts) {
		if a.ID == st.ReconnectID || accountProvider(a) == ProviderGoogle && strings.EqualFold(a.Address, p.Address) {
			_, held = a.Services[store.ServiceCalendar]
		}
	}
	return st.ReconnectID == "" || held, held, nil
}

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

// asksCalendar reports whether the adapter's mail sign-in also asks for
// calendar, so the token's scopes say exactly what calendar access there is.
func asksCalendar(ad Adapter) bool {
	g, ok := ad.(*GoogleAdapter)
	return ok && g.calendar != nil
}

// noGmailAdvice says what to do about an account with no Gmail whose sign-in
// brought no calendar either: only a sign-in that asked for calendar can be
// repeated with it allowed.
func noGmailAdvice(g *GoogleAdapter, st store.ConnectState) string {
	switch {
	case g.calendar == nil:
		return ""
	case st.ReconnectID != "":
		return " To connect its calendar, press Connect on the accounts page, choose Google and allow both calendar permissions."
	}
	return " Connect again and allow both calendar permissions to connect its calendar."
}

// setCalendar makes the calendar grant match the scopes the new token carries.
func setCalendar(services map[string]store.ServiceGrant, granted []string, now time.Time) {
	cal := scopes.Of(scopes.Google, scopes.Calendar, granted)
	if len(cal) == 0 {
		delete(services, store.ServiceCalendar)
		return
	}
	services[store.ServiceCalendar] = store.ServiceGrant{Scopes: cal, GrantedAt: now}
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
