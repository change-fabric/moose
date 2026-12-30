package connect_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
)

// Every result leads with what happened, names the provider, and is marked bad
// only when something is left for the owner to do.
func TestEveryResultLeadsWithWhatHappened(t *testing.T) {
	r := newAPIRig(t, "", false)
	mail := store.ServiceGrant{Scopes: []string{connect.ScopeReadonly, connect.ScopeCompose}, GrantedAt: time.Now()}
	full := scopes.Required(scopes.Google, scopes.Calendar, "")
	put := func(id, status string, services map[string]store.ServiceGrant) {
		r.put(store.Account{ID: id, Nickname: id, Address: id + "@x.example", Status: status, Services: services})
	}
	put("mail", store.StatusOK, map[string]store.ServiceGrant{"mail": mail})
	put("both", store.StatusOK, map[string]store.ServiceGrant{"mail": mail, "calendar": {Scopes: full}})
	put("cal", store.StatusOK, map[string]store.ServiceGrant{"calendar": {Scopes: full}})
	put("part", store.StatusOK, map[string]store.ServiceGrant{"mail": mail, "calendar": {Scopes: full[:1]}})
	put("broken", store.StatusOK, map[string]store.ServiceGrant{"mail": mail, "calendar": {Scopes: full, LastError: store.FailAuth}})
	put("gone", store.StatusDisconnected, map[string]store.ServiceGrant{"mail": mail})

	for _, tc := range []struct {
		query, title, detail string
		bad                  bool
	}{
		{"connected=mail", "Mail connected", "Sending is off.", false},
		{"connected=both", "Mail and calendar connected", "Sending is off.", false},
		{"reconnected=both", "Mail and calendar reconnected", "Sending is off.", false},
		{"connected=both&calendar=unchecked", "Mail and calendar connected", "The calendar could not be checked just now.", false},
		{"connected=cal&nomail=no_gmail", "Calendar connected", "You are all set. This account has no Gmail.", false},
		{"reconnected=cal&nomail=declined", "Calendar reconnected", "You are all set. Mail is not connected.", false},
		{"granted=both", "Calendar connected", "", false},
		{"connected=part", "Mail connected, calendar only partly connected", "Use Grant missing calendar access to finish.", true},
		{"reconnected=part", "Mail reconnected, calendar only partly connected", "Use Grant missing calendar access to finish.", true},
		{"reconnected=broken", "Calendar not working yet", "You signed in, but the calendar still refuses moose. Mail is not affected. Reconnect to try again.", true},
		{"connected=mail&nocal=1", "Mail connected", "Calendar is not connected. Use Grant calendar to add it. Sending is off.", false},
		{"reconnected=mail&nocal=lost", "Mail reconnected, calendar no longer connected", "Use Grant calendar to add it again.", true},
		{"granted=part", "Calendar only partly connected", "Use Grant missing calendar access to finish.", true},
		{"sendoff=mail", "Sending turned off", "", false},
		{"disconnected=gone", "Account disconnected", "Its tokens were deleted.", false},
		{"disconnected=gone&access=kept", "Disconnected, but Google may still allow access", "myaccount.google.com/connections", true},
	} {
		t.Run(tc.query, func(t *testing.T) {
			_, body := r.get("/connect/api/accounts?" + tc.query)
			var got connect.AccountsResponse
			if err := json.Unmarshal([]byte(body), &got); err != nil || got.NoticeParts == nil {
				t.Fatalf("no notice (%v): %s", err, body)
			}
			n := got.NoticeParts
			id := strings.SplitN(strings.SplitN(tc.query, "&", 2)[0], "=", 2)[1]
			if n.Title != tc.title || !strings.HasSuffix(n.Account, " · "+id+"@x.example") || !strings.HasPrefix(n.Account, "Google") {
				t.Errorf("notice = %+v, want title %q", n, tc.title)
			}
			if (tc.detail == "") != (n.Detail == "") || !strings.Contains(n.Detail, tc.detail) {
				t.Errorf("detail = %q, want %q", n.Detail, tc.detail)
			}
			if got.NoticeBad != tc.bad {
				t.Errorf("notice_bad = %v, want %v", got.NoticeBad, tc.bad)
			}
			if !strings.HasPrefix(got.Notice, tc.title+": ") {
				t.Errorf("notice string = %q", got.Notice)
			}
		})
	}
	if _, body := r.get("/connect/api/accounts"); strings.Contains(body, "notice_parts") {
		t.Error("a plain load carries a notice")
	}
}

// A sign-in that comes back without the calendar it asked for says so, and says
// it louder when the account had a calendar before.
func TestSignInWithoutTheCalendarSaysSo(t *testing.T) {
	r, _ := calRig(t)
	title := func(res *http.Response) string {
		t.Helper()
		_, page := r.get(res.Header.Get("Location"))
		_, rest, _ := strings.Cut(page, `role="status"><b>`)
		out, _, _ := strings.Cut(rest, "</b>")
		return out
	}
	r.scope = mailScopes
	res, _ := r.connectAccount("pat@example.com", nil)
	if loc := res.Header.Get("Location"); !strings.HasSuffix(loc, "&nocal=1") || title(res) != "Mail connected" {
		t.Errorf("first connect: %s, %q", loc, title(res))
	}
	id := url.Values{"account_id": {r.accounts()[0].ID}}
	if res, _ = r.connectAccount("pat@example.com", id); strings.Contains(res.Header.Get("Location"), "nocal") {
		t.Errorf("a mail-only reconnect did not ask for calendar, yet: %s", res.Header.Get("Location"))
	}
	for _, half := range strings.Fields(calScopes) {
		r.scope = mailScopes + " " + half
		if res, _ = r.connectAccount("pat@example.com", nil); title(res) != "Mail connected, calendar only partly connected" {
			t.Errorf("only %s: %q", half, title(res))
		}
	}
	r.scope = mailScopes + " " + calScopes
	r.connectAccount("pat@example.com", nil)
	r.scope = mailScopes
	if res, _ = r.connectAccount("pat@example.com", id); title(res) != "Mail reconnected, calendar no longer connected" {
		t.Errorf("a reconnect that lost the calendar: %q", title(res))
	}
}

// With calendar switched off, an old grant is not reported as connected.
func TestResultIgnoresCalendarWhenItIsOff(t *testing.T) {
	r := newRigCalendar(t, false)
	a := r.seed("Work", "w@x.example", 0, store.StatusOK)
	services := map[string]store.ServiceGrant{
		"mail":     {Scopes: a.Scopes},
		"calendar": {Scopes: scopes.Required(scopes.Google, scopes.Calendar, "")},
	}
	if err := r.st.UpdateAccount(context.Background(), a.Owner, a.ID, store.AccountPatch{Services: &services}); err != nil {
		t.Fatal(err)
	}
	if _, page := r.get(connect.PagePath + "?reconnected=" + a.ID); !strings.Contains(page, "<b>Mail reconnected</b>") {
		t.Error("the page claims a calendar this moose does not serve")
	}
}
