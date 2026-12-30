package connect_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/accountprov"
	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	caltools "github.com/change-fabric/moose/internal/calendar/tools"
	mailfake "github.com/change-fabric/moose/internal/email/fake"
	"github.com/change-fabric/moose/internal/email/provider"
	mailtools "github.com/change-fabric/moose/internal/email/tools"
)

type mailSource struct{ p provider.Provider }

func (m mailSource) Provider(context.Context, store.Account) (provider.Provider, error) {
	return m.p, nil
}

// callTool runs one tool in an in-memory session and decodes its answer.
func callTool(t *testing.T, register func(*sdk.Server), name string, out any) {
	t.Helper()
	ctx := context.Background()
	srv := sdk.NewServer(&sdk.Implementation{Name: "t", Version: "1"}, nil)
	register(srv)
	ct, st := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("%s: %v %+v", name, err, res)
	}
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

// Calendar fails with ErrAuth while mail works: the accounts page, its JSON API
// and both list_accounts tools name calendar and offer Reconnect, mail keeps
// working, and signing in again clears it even though the calendar service still
// holds an unexpired access token from the old grant.
func TestCalendarFailsWithErrAuthWhileMailWorks(t *testing.T) {
	r, _ := calRig(t)
	r.scope = mailScopes + " " + calScopes
	res, _ := r.connectAccount("pat@example.com", nil)
	r.wantStatus(res, http.StatusSeeOther)
	id := r.accounts()[0].ID

	// Each refresh mints at-1, at-2 and so on. Google refuses the first for calendar.
	var minted atomic.Int32
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"at-%d","token_type":"Bearer","expires_in":3600}`, minted.Add(1))
	}))
	defer tokens.Close()
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Header.Get("Authorization") == "Bearer at-1" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"secret detail about pat@example.com","errors":[{"reason":"insufficientPermissions"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"pat@example.com","summary":"Pat","primary":true,"accessRole":"owner","timeZone":"UTC"}]}`))
	}))
	defer google.Close()
	var logs bytes.Buffer
	src := &accountprov.Source{
		Store: r.st, Seal: r.seal, Log: slog.New(slog.NewJSONHandler(&logs, nil)), GoogleCalendarBaseURL: google.URL,
		OAuth: &oauth2.Config{ClientID: "id", ClientSecret: "s", Endpoint: oauth2.Endpoint{TokenURL: tokens.URL, AuthStyle: oauth2.AuthStyleInParams}},
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	calendar := func(s *sdk.Server) {
		caltools.Register(s, caltools.Deps{Store: r.st, Providers: src, FallbackOwner: owner, CursorKey: key})
	}
	mail := func(s *sdk.Server) {
		mailtools.Register(s, mailtools.Deps{Store: r.st, Providers: mailSource{mailfake.New()}, FallbackOwner: owner, CursorKey: key})
	}
	listCalendars := func() string {
		t.Helper()
		var out caltools.ListCalendarsOut
		callTool(t, calendar, caltools.ToolListCalendars, &out)
		return out.Accounts[0].Status
	}
	check := func(when string, failing bool) {
		t.Helper()
		want := struct{ cal, lastError, label, capState, capSummary string }{"granted", "", "Working", "granted", "Granted"}
		if failing {
			want = struct{ cal, lastError, label, capState, capSummary string }{"needs_reconnect", "provider_auth_failed", "Calendar needs reconnect", "needs_reconnect", "Needs reconnect"}
		}

		var cl caltools.ListAccountsOut
		callTool(t, calendar, caltools.ToolListAccounts, &cl)
		if a := cl.Accounts[0]; a.Status != "ok" || a.Calendar.Status != want.cal || a.Calendar.LastError != want.lastError {
			t.Errorf("%s: calendar_list_accounts = %s, calendar %+v", when, a.Status, a.Calendar)
		}
		var ml mailtools.ListAccountsOut
		callTool(t, mail, mailtools.ToolListAccounts, &ml)
		if a := ml.Accounts[0]; a.Status != "ok" || a.LastError != "" || a.ServiceErrors["calendar"] != want.lastError || len(a.ServiceErrors) > 1 {
			t.Errorf("%s: email_list_accounts = %s %q, service_errors %v", when, a.Status, a.LastError, a.ServiceErrors)
		}

		res, body := r.get("/connect/api/accounts")
		r.wantStatus(res, http.StatusOK)
		var api connect.AccountsResponse
		if err := json.Unmarshal([]byte(body), &api); err != nil {
			t.Fatal(err)
		}
		v := api.Accounts[0]
		if v.Status != "ok" || v.StatusLabel != want.label || v.Attention != failing {
			t.Errorf("%s: API account = %s %q attention %v", when, v.Status, v.StatusLabel, v.Attention)
		}
		for _, c := range v.Capabilities {
			if c.ID == connect.CapCalendar && (c.State != want.capState || c.Summary != want.capSummary || (c.Note != "") != failing) {
				t.Errorf("%s: API calendar = %+v", when, c)
			}
			if c.ID == connect.CapRead && c.State != "ok" {
				t.Errorf("%s: API read = %+v, want ok", when, c)
			}
		}
		var actions []string
		for _, a := range v.Actions {
			actions = append(actions, a.ID)
		}
		if got := strings.Contains(strings.Join(actions, " "), connect.ActReconnect); got != failing {
			t.Errorf("%s: API actions = %v", when, actions)
		}

		_, page := r.get(connect.PagePath)
		if got := strings.Contains(page, `<dt>Calendar</dt><dd class="bad">Needs reconnect</dd>`); got != failing {
			t.Errorf("%s: page calendar line needs reconnect = %v", when, got)
		}
		if got := strings.Contains(page, `<button class="primary" type="submit">Reconnect</button>`); got != failing {
			t.Errorf("%s: page offers Reconnect = %v", when, got)
		}
		if !strings.Contains(page, `<dt>Access</dt><dd class="ok">Working</dd>`) {
			t.Errorf("%s: page does not say mail works", when)
		}
	}
	searchMail := func(when string) {
		t.Helper()
		var out mailtools.SearchOut
		callTool(t, mail, "email_search", &out)
		if len(out.Accounts) != 1 || out.Accounts[0].Status != "ok" {
			t.Fatalf("%s: email_search accounts = %+v", when, out.Accounts)
		}
	}

	check("before any call", false)
	if got := listCalendars(); got != "needs_reauth" {
		t.Fatalf("calendar call = %q, want needs_reauth", got)
	}
	if l := logs.String(); !strings.Contains(l, `"status":403,"reason":"insufficientPermissions"`) || !strings.Contains(l, `"account":"`+id+`"`) || strings.Contains(l, "pat@example.com") || strings.Contains(l, "at-1") {
		t.Errorf("log = %s", l)
	}
	check("after calendar failed", true)
	searchMail("after calendar failed")
	check("after mail worked", true)

	// The button on the page: Google is asked for calendar again, and for mail,
	// so the new grant drops neither.
	state, loc := r.startConnect(url.Values{"account_id": {id}})
	asked := loc.Query().Get("scope")
	for _, sc := range append(scopes.Required(scopes.Google, scopes.Calendar, ""), connect.ScopeReadonly, connect.ScopeCompose) {
		if !strings.Contains(asked, sc) {
			t.Errorf("Reconnect asked for %q, missing %s", asked, sc)
		}
	}
	r.mu.Lock()
	r.codes["again"] = "pat@example.com"
	r.mu.Unlock()
	res, _ = r.callback(state, "again")
	r.wantStatus(res, http.StatusSeeOther)
	check("after reconnecting", false)
	if got := listCalendars(); got != "ok" {
		t.Fatalf("calendar call after reconnecting = %q, want ok: the old access token was reused", got)
	}
	check("after calendar worked", false)
}

// With no mail there is nothing left that works, so Access says so too.
func TestCalendarOnlyAccountSaysItNeedsReconnect(t *testing.T) {
	r, _ := calRig(t)
	r.connectCalendarOnly("pat@example.com", nil)
	a := r.accounts()[0]
	store.MarkServiceFailing(context.Background(), r.st, a, store.ServiceCalendar, store.FailAuth)
	_, page := r.get(connect.PagePath)
	if !strings.Contains(page, `<dt>Access</dt><dd class="bad">Needs reconnect</dd>`) || strings.Contains(page, "Mail is not affected") {
		t.Error("a calendar-only account whose calendar fails must not read as working")
	}
}

// After a sign-in or a calendar grant the calendar is read once. A refusal is
// recorded and the banner says so; any other failure claims neither.
func TestCalendarIsReadOnceAfterSignIn(t *testing.T) {
	refused := fmt.Errorf("%w: google calendar 403", provider.ErrAuth)
	for name, tc := range map[string]struct {
		err       error
		failing   bool
		says, not string
	}{
		"works":       {nil, false, "example.com.", "checked"},
		"refused":     {refused, true, "but its calendar still refuses moose", "Reconnected"},
		"unavailable": {errors.New("google calendar: 503"), false, "The calendar could not be checked just now.", "refuses"},
		"timed out":   {context.DeadlineExceeded, false, "The calendar could not be checked just now.", "refuses"},
	} {
		for _, flow := range []string{"reconnect", "grant"} {
			t.Run(name+" on "+flow, func(t *testing.T) {
				var reads int
				answer := error(nil)
				r := newRigWith(t, true, func(d *connect.Deps) {
					d.CalendarProfile = d.Profile
					d.CalendarCheck = func(ctx context.Context, a store.Account, ts oauth2.TokenSource) error {
						reads++
						if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > 10*time.Second {
							t.Error("the read has no short deadline")
						}
						if tok, err := ts.Token(); err != nil || tok.AccessToken != "at|pat@example.com" || a.ID == "" {
							t.Errorf("read with %v, %v for %q", tok, err, a.ID)
						}
						return answer
					}
				})
				r.scope = mailScopes + " " + calScopes
				r.connectAccount("pat@example.com", nil)
				a := r.accounts()[0]
				reads, answer = 0, tc.err

				var res *http.Response
				if flow == "grant" {
					state, _ := r.startGrant(a.ID)
					res, _ = r.finishGrant(state, "pat@example.com", calScopes)
				} else {
					res, _ = r.connectAccount("pat@example.com", url.Values{"account_id": {a.ID}})
				}
				r.wantStatus(res, http.StatusSeeOther)
				if reads != 1 {
					t.Errorf("calendar read %d times, want once", reads)
				}
				if got := r.accounts()[0].ServiceError(store.ServiceCalendar) != ""; got != tc.failing {
					t.Errorf("recorded failing = %v, want %v", got, tc.failing)
				}
				_, body := r.get("/connect/api/accounts?" + strings.SplitN(res.Header.Get("Location"), "?", 2)[1])
				var api connect.AccountsResponse
				if err := json.Unmarshal([]byte(body), &api); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(api.Notice, tc.says) || strings.Contains(api.Notice, tc.not) || api.NoticeBad != tc.failing {
					t.Errorf("notice = %q, bad %v", api.Notice, api.NoticeBad)
				}
			})
		}
	}
}

type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// The production check reads the account's own provider and tells a refusal from
// an outage. The log names the account id, never the address.
func TestCalendarCheckReadsTheProvider(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	for _, tc := range []struct {
		provider, host string
		status         int
	}{
		{store.ProviderGoogle, "www.googleapis.com", 200},
		{store.ProviderGoogle, "www.googleapis.com", 401},
		{store.ProviderGoogle, "www.googleapis.com", 500},
		{store.ProviderMicrosoft, "graph.microsoft.com", 200},
		{store.ProviderMicrosoft, "graph.microsoft.com", 401},
	} {
		var host, auth string
		http.DefaultTransport = roundTrip(func(r *http.Request) *http.Response {
			host, auth = r.URL.Host, r.Header.Get("Authorization")
			reason := map[int]string{401: "authError", 500: "backendError"}[tc.status]
			return &http.Response{StatusCode: tc.status, Header: http.Header{}, Request: r,
				Body: io.NopCloser(strings.NewReader(`{"error":{"message":"pat@example.com","errors":[{"reason":"` + reason + `"}]}}`))}
		})
		var logs bytes.Buffer
		check := connect.CalendarCheck(slog.New(slog.NewJSONHandler(&logs, nil)))
		err := check(context.Background(), store.Account{ID: "acc_x", Provider: tc.provider, Address: "pat@example.com"},
			oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "at"}))
		name := fmt.Sprintf("%s %d", tc.provider, tc.status)
		// A 200 with no calendars in it may still be an error, but never a refusal.
		if got := errors.Is(err, provider.ErrAuth); got != (tc.status == 401) || (tc.status == 500 && err == nil) {
			t.Errorf("%s: err = %v", name, err)
		}
		if host != tc.host || auth != "Bearer at" {
			t.Errorf("%s: read %s with %q", name, host, auth)
		}
		if l := logs.String(); (tc.status == 401) != strings.Contains(l, `"account":"acc_x"`) || strings.Contains(l, "pat@example.com") {
			t.Errorf("%s: log = %s", name, l)
		}
	}
	err := connect.CalendarCheck(slog.Default())(context.Background(), store.Account{Provider: store.ProviderSMTPIMAP}, nil)
	if err == nil || errors.Is(err, provider.ErrAuth) {
		t.Errorf("a provider with no calendar: %v", err)
	}
}

// A calendar call that began before a Microsoft reconnect cannot mark the grant
// the reconnect renewed, even when its scopes did not change.
func TestMicrosoftReconnectRenewsTheCalendarGrant(t *testing.T) {
	m := newMSRig(t)
	m.scope = msMail + " " + msCal + " openid profile email"
	m.connectMS(nil)
	a := m.accounts()[0]
	services := map[string]store.ServiceGrant{
		store.ServiceMail:     a.Services[store.ServiceMail],
		store.ServiceCalendar: {Scopes: strings.Fields(msCal), GrantedAt: epoch},
	}
	if err := m.st.UpdateAccount(context.Background(), a.Owner, a.ID, store.AccountPatch{Services: &services}); err != nil {
		t.Fatal(err)
	}
	before := m.accounts()[0]

	res, _ := m.connectMS(url.Values{"account_id": {a.ID}})
	m.wantStatus(res, http.StatusSeeOther)
	store.MarkServiceFailing(context.Background(), m.st, before, store.ServiceCalendar, store.FailAuth)
	after := m.accounts()[0]
	if g := after.Services[store.ServiceCalendar]; !g.GrantedAt.After(epoch) || len(g.Scopes) != 2 {
		t.Errorf("calendar grant after reconnecting = %+v", g)
	}
	if got := after.ServiceErrors(); got != nil {
		t.Errorf("a call from before the reconnect marked the new grant: %v", got)
	}
}
