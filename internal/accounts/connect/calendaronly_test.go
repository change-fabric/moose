package connect_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/provider"
)

// calRig is a rig whose Gmail profile lookup counts calls and whose calendar
// identity is the access token's address, as the primary calendar id would be.
func calRig(t *testing.T) (*rig, *atomic.Int32) {
	t.Helper()
	var gmail atomic.Int32
	r := newRigWith(t, true, func(d *connect.Deps) {
		inner := d.Profile
		d.Profile = func(ctx context.Context, ts oauth2.TokenSource) (connect.Profile, error) {
			gmail.Add(1)
			return inner(ctx, ts)
		}
		d.CalendarProfile = func(_ context.Context, ts oauth2.TokenSource) (connect.Profile, error) {
			tok, err := ts.Token()
			if err != nil {
				return connect.Profile{}, err
			}
			id := strings.ToLower(strings.TrimPrefix(tok.AccessToken, "at|"))
			return connect.Profile{Address: id, ProviderUID: id}, nil
		}
	})
	r.scope = scopes.GoogleCalendarEvents + " " + scopes.GoogleCalendarReadonly
	return r, &gmail
}

// connectCalendarOnly runs the calendar-only flow and returns the callback.
func (r *rig) connectCalendarOnly(address string, form url.Values) (*http.Response, string, url.Values) {
	r.t.Helper()
	res, body := r.post(connect.StartPathFor(connect.ProviderGoogleCalendar), form)
	r.wantStatus(res, http.StatusSeeOther)
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil || loc.Host != "accounts.example" {
		r.t.Fatalf("start redirected to %q (%s)", res.Header.Get("Location"), body)
	}
	r.mu.Lock()
	r.next++
	code := "code-cal-" + address + string(rune('a'+r.next))
	r.codes[code] = address
	r.mu.Unlock()
	res, body = r.callback(loc.Query().Get("state"), code)
	return res, body, loc.Query()
}

func TestCalendarOnlyConnectSkipsGmail(t *testing.T) {
	r, gmail := calRig(t)
	res, body, q := r.connectCalendarOnly("Pat@Example.com", nil)
	r.wantStatus(res, http.StatusSeeOther)
	if got := q.Get("scope"); got != scopes.GoogleCalendarEvents+" "+scopes.GoogleCalendarReadonly {
		t.Errorf("authorize scope = %q, want the two calendar scopes only (%s)", got, body)
	}
	if q.Get("redirect_uri") != r.app.URL+connect.CallbackPath {
		t.Errorf("redirect_uri = %q, want Google's own callback", q.Get("redirect_uri"))
	}
	if n := gmail.Load(); n != 0 {
		t.Fatalf("Gmail profile called %d times, want 0", n)
	}
	accts := r.accounts()
	if len(accts) != 1 {
		t.Fatalf("%d accounts, want 1", len(accts))
	}
	a := accts[0]
	if a.Provider != store.ProviderGoogle || a.SendEnabled {
		t.Errorf("account = %+v", a)
	}
	if got := strings.Join(a.ServiceNames(), ","); got != "calendar" {
		t.Errorf("services = %q, want calendar", got)
	}
	if _, ok := a.Services[store.ServiceMail]; ok {
		t.Error("a calendar-only account holds a mail grant")
	}
	for _, sc := range a.Scopes {
		if strings.Contains(sc, "gmail") {
			t.Errorf("scopes include %q", sc)
		}
	}
}

func TestCalendarOnlyIdentity(t *testing.T) {
	r, _ := calRig(t)
	r.connectCalendarOnly("Pat@Example.com", nil)
	a := r.accounts()[0]
	if a.ProviderUID != "pat@example.com" || a.Address != "pat@example.com" {
		t.Errorf("identity = %q / %q, want the lowercased primary calendar id", a.ProviderUID, a.Address)
	}
	// The same calendar again reattaches instead of adding a row.
	r.connectCalendarOnly("PAT@example.com", nil)
	if n := len(r.accounts()); n != 1 {
		t.Fatalf("%d accounts after connecting the same calendar twice, want 1", n)
	}
}

func TestCalendarOnlyThenGmailMerges(t *testing.T) {
	r, _ := calRig(t)
	r.connectCalendarOnly("pat@example.com", nil)
	before := r.accounts()[0]

	// Google reports the earlier calendar grant too (include_granted_scopes).
	r.scope = mailScopes + " " + calScopes
	res, _ := r.connectAccount("pat@example.com", nil)
	r.wantStatus(res, http.StatusSeeOther)

	accts := r.accounts()
	if len(accts) != 1 {
		t.Fatalf("%d accounts, want the Gmail grant to merge into the calendar row", len(accts))
	}
	a := accts[0]
	if a.ID != before.ID {
		t.Errorf("id changed: %s -> %s", before.ID, a.ID)
	}
	if got := strings.Join(a.ServiceNames(), ","); got != "mail,calendar" && got != "calendar,mail" {
		t.Errorf("services = %q, want both", got)
	}
	if cal := a.Services[store.ServiceCalendar]; len(cal.Scopes) != 2 {
		t.Errorf("calendar grant lost: %+v", cal)
	}
}

func TestCalendarOnlyOverConnectedMailIsRejected(t *testing.T) {
	r, _ := calRig(t)
	r.scope = connect.ScopeReadonly + " " + connect.ScopeCompose
	res, _ := r.connectAccount("pat@example.com", nil)
	r.wantStatus(res, http.StatusSeeOther)
	before := r.accounts()[0]

	r.scope = scopes.GoogleCalendarEvents + " " + scopes.GoogleCalendarReadonly
	res, body, _ := r.connectCalendarOnly("pat@example.com", nil)
	r.wantStatus(res, http.StatusConflict)
	if !strings.Contains(body, "allow both mail permissions") || strings.Contains(body, "Reconnect") {
		t.Errorf("body = %q", body)
	}
	after := r.accounts()
	if len(after) != 1 || !reflect.DeepEqual(after[0], before) {
		t.Errorf("account changed: before %+v after %+v", before, after)
	}
}

func TestCalendarOnlyHiddenFromMailTools(t *testing.T) {
	r, _ := calRig(t)
	r.connectCalendarOnly("pat@example.com", nil)
	a := r.accounts()[0]
	res, body := r.get(connect.APIPrefix + "accounts")
	r.wantStatus(res, http.StatusOK)
	var out connect.AccountsResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	var got *connect.AccountView
	for i := range out.Accounts {
		if out.Accounts[i].ID == a.ID {
			got = &out.Accounts[i]
		}
	}
	if got == nil {
		t.Fatal("account not listed")
	}
	if strings.Join(got.Services, ",") != "calendar" {
		t.Errorf("services = %v: mail tools filter on the mail service, so this must not list it", got.Services)
	}
	for _, act := range got.Actions {
		if act.ID == connect.ActEnableSend {
			t.Error("a calendar-only account offers Enable send")
		}
	}
	if len(got.States) != 0 {
		t.Errorf("states = %v: no send-permission reconnect for an account with no mail", got.States)
	}
}

func TestPickerHasOneGoogleEntry(t *testing.T) {
	r, _ := calRig(t)
	res, body := r.get(connect.APIPrefix + "accounts")
	r.wantStatus(res, http.StatusOK)
	var out connect.AccountsResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range out.Catalog {
		if strings.HasPrefix(e.ID, connect.ProviderGoogle) {
			ids = append(ids, e.ID)
		}
	}
	if len(ids) != 1 || ids[0] != connect.ProviderGoogle {
		t.Errorf("Google entries = %v, want one", ids)
	}
	if _, page := r.get(connect.PagePath); strings.Contains(page, connect.StartPathFor(connect.ProviderGoogleCalendar)) {
		t.Error("the plain page still offers a calendar-only button")
	}
}

const calScopes = scopes.GoogleCalendarEvents + " " + scopes.GoogleCalendarReadonly

// noGmail makes the rig's Gmail profile lookup answer err.
func noGmail(t *testing.T, err error) *rig {
	t.Helper()
	return newRigWith(t, true, func(d *connect.Deps) {
		d.Profile = func(context.Context, oauth2.TokenSource) (connect.Profile, error) { return connect.Profile{}, err }
		d.CalendarProfile = func(_ context.Context, ts oauth2.TokenSource) (connect.Profile, error) {
			tok, err := ts.Token()
			if err != nil {
				return connect.Profile{}, err
			}
			id := strings.TrimPrefix(tok.AccessToken, "at|")
			return connect.Profile{Address: id, ProviderUID: id}, nil
		}
	})
}

func TestGoogleConnectAsksForMailAndCalendarOnce(t *testing.T) {
	r, _ := calRig(t)
	_, loc := r.startConnect(nil)
	if got := loc.Query().Get("scope"); got != mailScopes+" "+calScopes {
		t.Errorf("scope = %q, want mail and calendar", got)
	}
	for _, reported := range []string{mailScopes + " " + calScopes, "-"} {
		r, _ := calRig(t)
		r.scope = reported
		res, _ := r.connectAccount("pat@example.com", nil)
		r.wantStatus(res, http.StatusSeeOther)
		a := r.accounts()[0]
		if len(a.Services[store.ServiceMail].Scopes) != 2 || len(a.Services[store.ServiceCalendar].Scopes) != 2 {
			t.Errorf("reported %q: services = %+v, want mail and calendar", reported, a.Services)
		}
	}
}

func TestGoogleConnectFollowsWhatWasGranted(t *testing.T) {
	for name, tc := range map[string]struct {
		noGmail        bool
		scope          string
		services, says string
	}{
		"no Gmail":          {true, mailScopes + " " + calScopes, "calendar", "Calendar connected|Google · pat@example.com|You are all set. This account has no Gmail."},
		"mail unticked":     {false, calScopes, "calendar", "Calendar connected|Google · pat@example.com|You are all set. Mail is not connected. If this account uses Gmail"},
		"calendar unticked": {false, mailScopes, "mail", "Mail connected|Google · pat@example.com|Calendar is not connected. Use Grant calendar to add it. Sending is off."},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := calRig(t)
			if tc.noGmail {
				r = noGmail(t, fmt.Errorf("wrapped: %w", provider.ErrNoMailbox))
			}
			r.scope = tc.scope
			res, body := r.connectAccount("pat@example.com", nil)
			if res.StatusCode != http.StatusSeeOther {
				t.Fatalf("status %d: %s", res.StatusCode, body)
			}
			a := r.accounts()[0]
			if got := strings.Join(a.ServiceNames(), ","); got != tc.services {
				t.Errorf("services = %q, want %q", got, tc.services)
			}
			if tc.services == "calendar" && strings.Contains(strings.Join(a.Scopes, " "), "gmail") {
				t.Errorf("recorded a Gmail scope: %v", a.Scopes)
			}
			_, page := r.get(res.Header.Get("Location"))
			for _, line := range strings.Split(tc.says, "|") {
				if !strings.Contains(page, line) {
					t.Errorf("page lacks %q", line)
				}
			}
			if strings.Contains(page, "not allowed") {
				t.Error("the page blames a permission moose cannot know about")
			}
		})
	}
}

func TestGoogleConnectSavesNothingWhenItCannotTell(t *testing.T) {
	for name, tc := range map[string]struct {
		err         error
		scope, says string
	}{
		"Gmail is down":             {provider.ErrUnavailable, mailScopes + " " + calScopes, "Could not read the mailbox"},
		"no Gmail and no calendar":  {provider.ErrNoMailbox, mailScopes, "This account has no Gmail"},
		"everything unticked":       {nil, "openid", "Permissions missing"},
		"half the calendar, alone":  {nil, scopes.GoogleCalendarReadonly, "Permissions missing"},
		"half the mail permissions": {nil, connect.ScopeReadonly + " " + calScopes, "Permissions missing"},
	} {
		t.Run(name, func(t *testing.T) {
			r := noGmail(t, tc.err)
			r.scope = tc.scope
			res, body := r.connectAccount("pat@example.com", nil)
			if res.StatusCode < 400 || !strings.Contains(body, tc.says) {
				t.Errorf("status %d, body %q, want %q", res.StatusCode, body, tc.says)
			}
			if n := len(r.accounts()); n != 0 {
				t.Errorf("%d accounts stored", n)
			}
		})
	}
}

func TestGoogleReconnectAsksForWhatTheAccountHolds(t *testing.T) {
	r, _ := calRig(t)
	r.scope = mailScopes + " " + calScopes
	r.connectAccount("pat@example.com", nil)
	a := r.accounts()[0]
	_, loc := r.startConnect(url.Values{"account_id": {a.ID}})
	if got := loc.Query().Get("scope"); got != mailScopes+" "+calScopes {
		t.Errorf("reconnect scope = %q, want mail and calendar", got)
	}
	// The new token has no calendar, so the record must not claim it.
	r.scope = mailScopes
	r.connectAccount("pat@example.com", url.Values{"account_id": {a.ID}})
	a = r.accounts()[0]
	if got := strings.Join(a.ServiceNames(), ","); got != "mail" {
		t.Errorf("services = %q after calendar was unticked, want mail", got)
	}
	_, loc = r.startConnect(url.Values{"account_id": {a.ID}})
	if got := loc.Query().Get("scope"); got != mailScopes {
		t.Errorf("mail-only reconnect scope = %q", got)
	}
	r.scope = "-" // Google omits scope when it equals the request, mail alone here
	r.connectAccount("pat@example.com", url.Values{"account_id": {a.ID}})
	if got := strings.Join(r.accounts()[0].ServiceNames(), ","); got != "mail" {
		t.Errorf("services = %q, want no calendar the request never named", got)
	}
}

func TestReconnectAfterGmailIsTurnedOffKeepsTheCalendar(t *testing.T) {
	off := false
	r := newRigWith(t, true, func(d *connect.Deps) {
		inner := d.Profile
		d.Profile = func(ctx context.Context, ts oauth2.TokenSource) (connect.Profile, error) {
			if off {
				return connect.Profile{}, provider.ErrNoMailbox
			}
			return inner(ctx, ts)
		}
		d.CalendarProfile = func(context.Context, oauth2.TokenSource) (connect.Profile, error) {
			return connect.Profile{Address: "pat@example.com", ProviderUID: "pat@example.com"}, nil
		}
	})
	r.scope = mailScopes
	r.connectAccount("pat@example.com", nil)
	a := r.accounts()[0]
	if err := r.st.UpdateAccount(context.Background(), owner, a.ID, store.AccountPatch{SendEnabled: store.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	off = true
	// Mail alone was asked for, so the advice is to connect again, not to retry.
	form := url.Values{"account_id": {a.ID}}
	res, body := r.connectAccount("pat@example.com", form)
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(body, "press Connect on the accounts page") {
		t.Fatalf("mail-only reconnect: %d %q", res.StatusCode, body)
	}
	if got := r.accounts()[0]; !got.SendEnabled || strings.Join(got.ServiceNames(), ",") != "mail" {
		t.Errorf("a refused reconnect changed the account: %+v", got)
	}
	r.scope = mailScopes + " " + calScopes
	res, body = r.connectAccount("pat@example.com", nil)
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	got := r.accounts()
	if len(got) != 1 || got[0].ID != a.ID || strings.Join(got[0].ServiceNames(), ",") != "calendar" || got[0].SendEnabled || strings.Contains(strings.Join(got[0].Scopes, " "), "gmail") {
		t.Errorf("account = %+v, want the same account with calendar alone and sending off", got)
	}
	// From here Reconnect asks for the calendar alone.
	if _, loc := r.startConnect(form); loc.Query().Get("scope") != calScopes {
		t.Errorf("reconnect scope = %q", loc.Query().Get("scope"))
	}
}

func TestMailDeclinedOnAConnectedAccountSaysWhatToAllow(t *testing.T) {
	r, _ := calRig(t)
	r.scope = mailScopes + " " + calScopes
	r.connectAccount("pat@example.com", nil)
	before := r.accounts()[0]
	r.scope = calScopes
	for name, form := range map[string]url.Values{"Connect": nil, "Reconnect": {"account_id": {before.ID}}} {
		res, body := r.connectAccount("pat@example.com", form)
		if res.StatusCode != http.StatusConflict || !strings.Contains(body, "allow both mail permissions") {
			t.Errorf("%s: %d %q", name, res.StatusCode, body)
		}
		if got := r.accounts()[0]; !reflect.DeepEqual(got, before) {
			t.Errorf("%s changed the account: %+v", name, got)
		}
	}
}

func TestNoGmailWithCalendarOffGivesNoCalendarAdvice(t *testing.T) {
	r := newRigWith(t, false, func(d *connect.Deps) {
		d.Profile = func(context.Context, oauth2.TokenSource) (connect.Profile, error) {
			return connect.Profile{}, provider.ErrNoMailbox
		}
	})
	res, body := r.connectAccount("pat@example.com", nil)
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(body, "This account has no Gmail") || strings.Contains(body, "calendar") {
		t.Errorf("status %d, body %q", res.StatusCode, body)
	}
}

func TestDisconnectedMailAccountCanReturnCalendarOnly(t *testing.T) {
	r, _ := calRig(t)
	r.scope = mailScopes + " " + calScopes
	r.connectAccount("pat@example.com", nil)
	a := r.accounts()[0]
	if err := r.st.DisconnectAccount(context.Background(), owner, a.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.scope = calScopes
	res, body := r.connectAccount("pat@example.com", nil)
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	got := r.accounts()[0]
	if strings.Join(got.ServiceNames(), ",") != "calendar" || strings.Contains(strings.Join(got.Scopes, " "), "gmail") {
		t.Errorf("account = %+v, want calendar alone", got)
	}
}

func TestCalendarOnlyDeniedAndMissingScopes(t *testing.T) {
	r, _ := calRig(t)
	state, _ := func() (string, *url.URL) {
		res, _ := r.post(connect.StartPathFor(connect.ProviderGoogleCalendar), nil)
		loc, _ := url.Parse(res.Header.Get("Location"))
		return loc.Query().Get("state"), loc
	}()
	res, body := r.get(connect.CallbackPath + "?" + url.Values{"state": {state}, "error": {"access_denied"}}.Encode())
	r.wantStatus(res, http.StatusBadRequest)
	for _, want := range []string{"Google did not connect the calendar", "consent screen", "test users"} {
		if !strings.Contains(body, want) {
			t.Errorf("denied page lacks %q", want)
		}
	}
	// Only one of the two scopes granted: nothing is stored.
	r.scope = scopes.GoogleCalendarReadonly
	res, body, _ = r.connectCalendarOnly("pat@example.com", nil)
	r.wantStatus(res, http.StatusBadRequest)
	if !strings.Contains(body, "calendar.events") || len(r.accounts()) != 0 {
		t.Errorf("partial grant: %d accounts, body %q", len(r.accounts()), body)
	}
}

func TestCalendarOnlyReconnectStaysCalendarOnly(t *testing.T) {
	r, _ := calRig(t)
	r.connectCalendarOnly("pat@example.com", nil)
	a := r.accounts()[0]
	if err := r.st.UpdateAccount(context.Background(), owner, a.ID, store.AccountPatch{Status: store.Ptr(store.StatusNeedsReauth)}); err != nil {
		t.Fatal(err)
	}
	// The row's Reconnect button posts to the account's own provider, google.
	state, loc := r.startConnect(url.Values{"account_id": {a.ID}})
	if got := loc.Query().Get("scope"); strings.Contains(got, "gmail") {
		t.Errorf("reconnect asked for %q", got)
	}
	r.mu.Lock()
	r.codes["c-re"] = "pat@example.com"
	r.mu.Unlock()
	res, _ := r.callback(state, "c-re")
	r.wantStatus(res, http.StatusSeeOther)
	got := r.accounts()[0]
	if got.Status != store.StatusOK {
		t.Errorf("after reconnect: %+v", got)
	}
	if _, ok := got.Services[store.ServiceMail]; ok {
		t.Errorf("reconnect added a mail grant: %+v", got.Services)
	}
}

func TestGoogleCalendarAdapterWording(t *testing.T) {
	cfg := connect.GoogleConfig("id", "secret", "https://moose.test")
	ad := connect.NewGoogleCalendarAdapter(cfg, func(context.Context, oauth2.TokenSource) (connect.Profile, error) {
		return connect.Profile{}, nil
	})
	if ad.Name() != connect.ProviderGoogleCalendar || ad.AccountProvider() != store.ProviderGoogle || !ad.CalendarOnly() {
		t.Errorf("identity: %s / %s", ad.Name(), ad.AccountProvider())
	}
	if got := ad.OAuthConfig(nil).Scopes; strings.Join(got, " ") != scopes.GoogleCalendarEvents+" "+scopes.GoogleCalendarReadonly {
		t.Errorf("scopes = %v", got)
	}
	if ad.ReconnectConfig(store.Account{}) != ad.OAuthConfig(nil) {
		t.Error("reconnect config differs")
	}
	if _, err := ad.GrantConfig(store.ServiceCalendar, store.Account{}); err == nil {
		t.Error("a calendar-only connect has nothing to grant")
	}
	if opts := ad.AuthOptions("pat@example.com"); len(opts) != 3 {
		t.Errorf("reconnect options = %d, want offline, consent and login_hint", len(opts))
	}
	if all, mail := ad.Grant(nil); len(all) != 2 || mail != nil {
		t.Errorf("Grant(nil) = %v, %v", all, mail)
	}
	if all, mail := ad.Grant([]string{scopes.GoogleCalendarReadonly, connect.ScopeReadonly}); len(all) != 1 || mail != nil {
		t.Errorf("Grant drops non-calendar scopes: %v, %v", all, mail)
	}
	if m := ad.MissingScopes(nil, nil); m != nil {
		t.Errorf("no reported scopes is complete, got %v", m)
	}
	if m := ad.MissingScopes([]string{scopes.GoogleCalendarEvents}, nil); len(m) != 1 || m[0] != "calendar.readonly" {
		t.Errorf("missing = %v", m)
	}
	if ec := ad.CallbackError("server_error", ""); !strings.Contains(ec.Message, "server_error") {
		t.Errorf("copy = %+v", ec)
	}
	if ad.Label() == "" || strings.Contains(ad.Help(), "mail scope") || ad.Help() == "" {
		t.Errorf("label %q help %q", ad.Label(), ad.Help())
	}
}
