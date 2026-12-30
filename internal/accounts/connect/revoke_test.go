package connect_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/store"
)

// revokeRig records the refresh tokens a disconnect revokes, answering err.
func revokeRig(t *testing.T, err error) (*rig, *[]string) {
	t.Helper()
	var got []string
	r := newRigWith(t, true, func(d *connect.Deps) {
		d.RevokeGoogle = func(_ context.Context, refresh string) error {
			got = append(got, refresh)
			return err
		}
	})
	return r, &got
}

func TestDisconnectRevokesTheGoogleGrant(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		kept bool
	}{"revoked": {nil, false}, "Google is down": {errors.New("down"), true}} {
		t.Run(name, func(t *testing.T) {
			r, got := revokeRig(t, tc.err)
			res, _ := r.connectAccount("pat@example.com", nil)
			r.wantStatus(res, http.StatusSeeOther)
			path := "/connect/accounts/" + r.accounts()[0].ID + "/disconnect"

			r.post(path, url.Values{"confirm": {"wrong"}})
			if len(*got) != 0 {
				t.Fatal("a wrong confirmation revoked the grant")
			}
			res, _ = r.post(path, url.Values{"confirm": {"pat@example.com"}})
			r.wantStatus(res, http.StatusSeeOther)
			if len(*got) != 1 || (*got)[0] != "1//refresh-for-pat@example.com" {
				t.Errorf("revoked %q, want the account's refresh token once", *got)
			}
			a := r.accounts()[0]
			if a.Status != store.StatusDisconnected || len(a.RefreshToken) != 0 {
				t.Errorf("after disconnect: %+v", a)
			}
			_, page := r.get(res.Header.Get("Location"))
			if strings.Contains(page, "Google did not confirm") != tc.kept {
				t.Errorf("page says the grant was kept = %v, want %v", !tc.kept, tc.kept)
			}
			_, query, _ := strings.Cut(res.Header.Get("Location"), "?")
			_, b := r.get("/connect/api/accounts?" + query)
			var list connect.AccountsResponse
			if err := json.Unmarshal([]byte(b), &list); err != nil || list.NoticeBad != tc.kept {
				t.Errorf("notice_bad = %v (%v), want %v", list.NoticeBad, err, tc.kept)
			}
		})
	}
}

func TestDisconnectAPIReportsAKeptGrant(t *testing.T) {
	r, _ := revokeRig(t, errors.New("down"))
	r.connectAccount("pat@example.com", nil)
	res, b := (&apiRig{r}).mutate("POST", "/connect/api/accounts/"+r.accounts()[0].ID+"/disconnect", map[string]string{"confirm": "pat@example.com"})
	var out connect.ActionResponse
	if err := json.Unmarshal([]byte(b), &out); err != nil || res.StatusCode != http.StatusOK || !out.GoogleKept || out.Account.Status != store.StatusDisconnected {
		t.Fatalf("disconnect = %d %s (%v)", res.StatusCode, b, err)
	}
}

func TestDisconnectLeavesOtherProvidersAlone(t *testing.T) {
	r, got := revokeRig(t, nil)
	a := store.Account{Owner: owner, ID: store.NewAccountID(), Provider: store.ProviderProton, ProviderUID: "p@x.example", Address: "p@x.example",
		Nickname: "P", Status: store.StatusOK, RefreshToken: []byte("sealed")}
	if err := r.st.CreateAccount(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	res, _ := r.post("/connect/accounts/"+a.ID+"/disconnect", url.Values{"confirm": {a.Address}})
	r.wantStatus(res, http.StatusSeeOther)
	if len(*got) != 0 || strings.Contains(res.Header.Get("Location"), "access=") {
		t.Errorf("a Proton disconnect went to Google: %q %s", *got, res.Header.Get("Location"))
	}
}

func TestGoogleRevoke(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		ok     bool
	}{
		"revoked":    {200, "{}", true},
		"dead token": {400, `{"error":"invalid_token"}`, false},
		"refused":    {400, `{"error":"invalid_request"}`, false},
		"down":       {503, "busy", false},
	} {
		t.Run(name, func(t *testing.T) {
			var method, token, query string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				method, token, query = req.Method, req.PostFormValue("token"), req.URL.RawQuery
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			err := connect.GoogleRevoke(srv.Client(), srv.URL)(context.Background(), "1//secret")
			if (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok %v", err, tc.ok)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Errorf("the error carries the token: %v", err)
			}
			if method != http.MethodPost || token != "1//secret" || query != "" {
				t.Errorf("sent %s token=%q query=%q, want the token in a POST body", method, token, query)
			}
		})
	}
}

// The calendar-only account is the reported case: its calendar was missing from
// Google's list on the next connect.
func TestDisconnectRevokesACalendarOnlyAccount(t *testing.T) {
	var got []string
	r := newRigWith(t, true, func(d *connect.Deps) {
		d.CalendarProfile = func(context.Context, oauth2.TokenSource) (connect.Profile, error) {
			return connect.Profile{Address: "pat@example.com", ProviderUID: "pat@example.com"}, nil
		}
		d.RevokeGoogle = func(_ context.Context, refresh string) error {
			got = append(got, refresh)
			return nil
		}
	})
	r.scope = calScopes
	r.connectAccount("pat@example.com", nil)
	a := r.accounts()[0]
	if strings.Join(a.ServiceNames(), ",") != "calendar" {
		t.Fatalf("services = %v, want calendar only", a.ServiceNames())
	}
	r.post("/connect/accounts/"+a.ID+"/disconnect", url.Values{"confirm": {a.Address}})
	if len(got) != 1 || got[0] != "1//refresh-for-pat@example.com" {
		t.Errorf("revoked %q, want the account's refresh token once", got)
	}
}

func TestDisconnectWithoutARevokerSaysTheGrantWasKept(t *testing.T) {
	r := newRig(t)
	r.connectAccount("pat@example.com", nil)
	res, _ := r.post("/connect/accounts/"+r.accounts()[0].ID+"/disconnect", url.Values{"confirm": {"pat@example.com"}})
	if !strings.Contains(res.Header.Get("Location"), "access=kept") {
		t.Errorf("location = %q, want access=kept", res.Header.Get("Location"))
	}
}
