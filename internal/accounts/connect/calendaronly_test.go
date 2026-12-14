package connect_test

import (
	"reflect"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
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

	r.scope = connect.ScopeReadonly + " " + connect.ScopeCompose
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
	if !strings.Contains(body, "already has mail connected") {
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

func TestCalendarOnlyEntryInPicker(t *testing.T) {
	r, _ := calRig(t)
	res, body := r.get(connect.APIPrefix + "accounts")
	r.wantStatus(res, http.StatusOK)
	var out connect.AccountsResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	var e *connect.Entry
	for i := range out.Catalog {
		if out.Catalog[i].ID == connect.ProviderGoogleCalendar {
			e = &out.Catalog[i]
		}
	}
	if e == nil {
		t.Fatal("no Google calendar only entry")
	}
	if e.Label != "Google calendar only" || e.Availability != connect.Active || !e.Capabilities.Calendar || e.Capabilities.Read {
		t.Errorf("entry = %+v", e)
	}
	for _, id := range []string{connect.StateUnverifiedApp, connect.StateGoogle403} {
		if _, ok := e.State(id); !ok {
			t.Errorf("no %s copy", id)
		}
	}
	// Off without the calendar service or without an identity lookup.
	r2 := newRigCalendar(t, true)
	_, body = r2.get(connect.APIPrefix + "accounts")
	if strings.Contains(body, connect.ProviderGoogleCalendar) {
		t.Error("entry offered without a calendar identity lookup")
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
