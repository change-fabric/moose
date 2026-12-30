package connect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/calendar/google"
	calgraph "github.com/change-fabric/moose/internal/calendar/graph"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/graphapi"
)

// calendarCheckTimeout bounds the read a sign-in waits for.
const calendarCheckTimeout = 5 * time.Second

// calendarUnchecked is the redirect's calendar parameter when the read did not
// finish or failed for a reason that says nothing about access.
const calendarUnchecked = "unchecked"

// CalendarCheckFunc makes one cheap calendar read for a with the token a
// sign-in just returned. It wraps provider.ErrAuth when access is refused.
type CalendarCheckFunc func(ctx context.Context, a store.Account, ts oauth2.TokenSource) error

// CalendarCheck is the production check: it lists the account's calendars.
func CalendarCheck(log *slog.Logger) CalendarCheckFunc {
	return func(ctx context.Context, a store.Account, ts oauth2.TokenSource) error {
		l := log.With("account", a.ID, "service", store.ServiceCalendar)
		var err error
		switch accountProvider(a) {
		case ProviderGoogle:
			c := google.New(ts)
			c.Log = l
			_, err = c.ListCalendars(ctx)
		case ProviderMicrosoft:
			g := graphapi.New(ts)
			g.Log = l
			_, err = calgraph.New(g, calgraph.Options{Self: a.Address, Personal: scopes.IsPersonalMicrosoft(a.ProviderUID)}).ListCalendars(ctx)
		default:
			err = fmt.Errorf("connect: no calendar check for provider %q", a.Provider)
		}
		return err
	}
}

// checkCalendar reads a's calendar once after a sign-in stored its grant, so
// the page does not call a calendar working on the consent record alone. A
// refusal is recorded on the calendar service. The answer is added to dest only
// when the read settled nothing.
func (s *Server) checkCalendar(ctx context.Context, owner, id string, tok *oauth2.Token, dest string) string {
	if !s.d.CalendarEnabled || s.d.CalendarCheck == nil {
		return dest
	}
	a, err := s.d.Store.GetAccount(ctx, owner, id)
	if err != nil {
		return dest + "&calendar=" + url.QueryEscape(calendarUnchecked)
	}
	g, ok := a.Services[store.ServiceCalendar]
	if !ok || len(scopes.Missing(accountProvider(a), store.ServiceCalendar, a.ProviderUID, g.Scopes)) > 0 {
		return dest // nothing granted, or only part: the page already says so
	}
	cctx, cancel := context.WithTimeout(ctx, calendarCheckTimeout)
	defer cancel()
	switch err = s.d.CalendarCheck(cctx, a, oauth2.StaticTokenSource(tok)); {
	case err == nil:
		return dest
	case errors.Is(err, provider.ErrAuth):
		store.MarkServiceFailing(ctx, s.d.Store, a, store.ServiceCalendar, store.FailAuth)
		return dest
	}
	s.d.Log.Warn("connect: calendar not checked after sign-in", "account", a.ID, "timeout", errors.Is(err, context.DeadlineExceeded))
	return dest + "&calendar=" + url.QueryEscape(calendarUnchecked)
}
