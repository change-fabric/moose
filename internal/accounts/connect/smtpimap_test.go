package connect_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/smtpimap"
	"github.com/change-fabric/moose/internal/email/smtpimap/smtpimaptest"
)

const aliceAddr = "alice@qa.test"

type smtpRig struct {
	*rig
	mail  *smtpimaptest.Server
	dials atomic.Int64
}

// newSMTPRig is the connect server with the SMTP and IMAP provider on, over an
// in-process mail server that knows alice and bob.
func newSMTPRig(t *testing.T) *smtpRig {
	t.Helper()
	srv, err := smtpimaptest.New(map[string]string{aliceAddr: "alice-pw", "bob@qa.test": "bob-pw"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	sr := &smtpRig{mail: srv}
	sr.rig = newRigWith(t, true, func(d *connect.Deps) {
		d.SMTPIMAP = &connect.SMTPIMAPDeps{
			AllowedHost: func(h string) bool { return h == smtpimaptest.Host },
			RootCAs:     srv.Roots,
			Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
				sr.dials.Add(1)
				return smtpimaptest.Dial(ctx, network, addr)
			},
		}
	})
	return sr
}

func (r *smtpRig) form(address, password string) url.Values {
	return url.Values{
		"address": {address}, "username": {address}, "password": {password},
		"smtp_host": {smtpimaptest.Host}, "smtp_port": {strconv.Itoa(r.mail.SMTPPort)},
		"imap_host": {smtpimaptest.Host}, "imap_port": {strconv.Itoa(r.mail.IMAPPort)},
	}
}

func (r *smtpRig) storedAccounts() []store.Account {
	var out []store.Account
	for _, a := range r.accounts() {
		if a.Provider == store.ProviderSMTPIMAP {
			out = append(out, a)
		}
	}
	return out
}

func TestSMTPIMAPConnectVerifiesThenStoresASealedCredential(t *testing.T) {
	r := newSMTPRig(t)
	res, body := r.post(connect.SMTPIMAPPath, r.form(aliceAddr, "alice-pw"))
	r.wantStatus(res, http.StatusSeeOther)
	accts := r.storedAccounts()
	if len(accts) != 1 {
		t.Fatalf("stored %d smtpimap accounts, want 1 (%s)", len(accts), body)
	}
	a := accts[0]
	if got := res.Header.Get("Location"); got != connect.PagePath+"?connected="+a.ID {
		t.Errorf("Location = %q", got)
	}
	if a.Address != aliceAddr || a.Status != store.StatusOK || a.SendEnabled {
		t.Errorf("account = %+v, want ok, send off", a)
	}
	if bytes.Contains(a.RefreshToken, []byte("alice-pw")) || bytes.Contains(a.RefreshToken, []byte(`"password"`)) {
		t.Fatal("the stored credential holds the password in the clear")
	}
	blob, err := r.seal.Open(context.Background(), a.RefreshToken, envelope.Context{Owner: owner, AccountID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	cred, err := smtpimap.ParseCredential(blob)
	if err != nil || cred.Password != "alice-pw" || cred.SMTPHost != smtpimaptest.Host || cred.IMAPPort != r.mail.IMAPPort || cred.Username != aliceAddr {
		t.Fatalf("sealed credential = %v, %v", cred, err)
	}
	if strings.Contains(cred.String(), "alice-pw") || strings.Contains(strings.ReplaceAll(cred.String(), "password redacted", ""), "pw") {
		t.Errorf("Credential.String leaks the password: %s", cred)
	}
	if r.dials.Load() == 0 {
		t.Error("connect stored the account without logging in to the servers")
	}
}

func TestSMTPIMAPWrongPasswordStoresNothingAndEchoesNothing(t *testing.T) {
	r := newSMTPRig(t)
	res, body := r.post(connect.SMTPIMAPPath, r.form(aliceAddr, "not-the-password"))
	r.wantStatus(res, http.StatusUnauthorized)
	if len(r.storedAccounts()) != 0 {
		t.Fatal("a refused login stored an account")
	}
	if strings.Contains(body, "not-the-password") || !strings.Contains(body, "refused the login") || !strings.Contains(body, "Nothing was saved") {
		t.Errorf("body = %s", body)
	}
}

func TestSMTPIMAPHostOffTheAllowlistIsRefusedBeforeAnyNetworkCall(t *testing.T) {
	r := newSMTPRig(t)
	for name, mod := range map[string]func(url.Values){
		"smtp": func(f url.Values) { f.Set("smtp_host", "smtp.evil.example") },
		"imap": func(f url.Values) { f.Set("imap_host", "imap.evil.example") },
	} {
		f := r.form(aliceAddr, "alice-pw")
		mod(f)
		res, body := r.post(connect.SMTPIMAPPath, f)
		r.wantStatus(res, http.StatusForbidden)
		if !strings.Contains(body, "evil.example is not an allowed mail server") {
			t.Errorf("%s: body = %s", name, body)
		}
	}
	if r.dials.Load() != 0 {
		t.Errorf("%d connections were opened for refused hosts", r.dials.Load())
	}
	if len(r.storedAccounts()) != 0 {
		t.Fatal("a refused host stored an account")
	}
}

func TestSMTPIMAPFormChecks(t *testing.T) {
	r := newSMTPRig(t)
	cases := map[string]func(url.Values){
		"no address":     func(f url.Values) { f.Set("address", "") },
		"bad address":    func(f url.Values) { f.Set("address", "not-an-address") },
		"url as host":    func(f url.Values) { f.Set("smtp_host", "smtp://localhost") },
		"host with port": func(f url.Values) { f.Set("imap_host", "localhost:993") },
		"port zero":      func(f url.Values) { f.Set("smtp_port", "0") },
		"port too big":   func(f url.Values) { f.Set("imap_port", "70000") },
		"port text":      func(f url.Values) { f.Set("imap_port", "x") },
		"no username":    func(f url.Values) { f.Set("username", "") },
		"no password":    func(f url.Values) { f.Set("password", "") },
	}
	for name, mod := range cases {
		f := r.form(aliceAddr, "alice-pw")
		mod(f)
		res, _ := r.post(connect.SMTPIMAPPath, f)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, res.StatusCode)
		}
	}
	if r.dials.Load() != 0 || len(r.storedAccounts()) != 0 {
		t.Fatalf("an invalid form dialed %d times and stored %d accounts", r.dials.Load(), len(r.storedAccounts()))
	}
}

func TestSMTPIMAPConnectNeedsSessionAndCSRF(t *testing.T) {
	r := newSMTPRig(t)
	f := r.form(aliceAddr, "alice-pw")
	f.Set("csrf", "wrong")
	if res, _ := r.postRaw(connect.SMTPIMAPPath, f, nil); res.StatusCode != http.StatusForbidden {
		t.Errorf("wrong csrf: %d, want 403", res.StatusCode)
	}
	f.Set("csrf", r.csrf())
	if res, _ := r.postRaw(connect.SMTPIMAPPath, f, map[string]string{"Origin": "https://evil.example"}); res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign origin: %d, want 403", res.StatusCode)
	}
	r.logout()
	if res, _ := r.post(connect.SMTPIMAPPath, r.form(aliceAddr, "alice-pw")); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("signed out: %d, want 401", res.StatusCode)
	}
	if r.dials.Load() != 0 || len(r.storedAccounts()) != 0 {
		t.Fatal("a refused request touched the network or the store")
	}
}

func TestSMTPIMAPConnectingAgainReplacesTheCredentialAndKeepsTheAccount(t *testing.T) {
	r := newSMTPRig(t)
	r.post(connect.SMTPIMAPPath, r.form(aliceAddr, "alice-pw"))
	first := r.storedAccounts()[0]
	// A refused login left it needing reconnect; connecting the same address
	// (any letter case) restores it.
	if err := r.st.UpdateAccount(context.Background(), owner, first.ID, store.AccountPatch{Status: store.Ptr(store.StatusNeedsReauth)}); err != nil {
		t.Fatal(err)
	}
	f := r.form("Alice@QA.test", "alice-pw")
	f.Set("username", aliceAddr)
	res, _ := r.post(connect.SMTPIMAPPath, f)
	r.wantStatus(res, http.StatusSeeOther)
	accts := r.storedAccounts()
	if len(accts) != 1 || accts[0].ID != first.ID {
		t.Fatalf("accounts after reconnect = %+v, want the one account", accts)
	}
	if accts[0].Status != store.StatusOK {
		t.Errorf("status after reconnect = %q, want ok", accts[0].Status)
	}
	if accts[0].Version <= first.Version {
		t.Errorf("credential version %d did not advance past %d", accts[0].Version, first.Version)
	}
}

func TestSMTPIMAPHasNoOAuthRoutes(t *testing.T) {
	r := newSMTPRig(t)
	for _, c := range []struct{ method, path string }{
		{"POST", connect.StartPathFor("smtpimap")},
		{"GET", connect.CallbackPathFor("smtpimap") + "?code=x&state=y"},
	} {
		var res *http.Response
		if c.method == "POST" {
			res, _ = r.post(c.path, nil)
		} else {
			res, _ = r.get(c.path)
		}
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", c.method, c.path, res.StatusCode)
		}
	}
}

func TestSMTPIMAPOffMeansNoRouteAndNoCatalogRow(t *testing.T) {
	r := newRig(t)
	res, _ := r.post(connect.SMTPIMAPPath, url.Values{"address": {aliceAddr}})
	r.wantStatus(res, http.StatusNotFound)
	_, body := r.get("/connect/api/accounts")
	if strings.Contains(body, "smtpimap") || strings.Contains(body, "Other mail") {
		t.Errorf("the catalog lists smtpimap while it is off: %s", body)
	}
}

func TestSMTPIMAPCatalogRowAndAccountView(t *testing.T) {
	r := newSMTPRig(t)
	r.post(connect.SMTPIMAPPath, r.form(aliceAddr, "alice-pw"))
	a := r.storedAccounts()[0]
	// A refused login on a later call leaves the account needing reconnect.
	if err := r.st.UpdateAccount(context.Background(), owner, a.ID, store.AccountPatch{Status: store.Ptr(store.StatusNeedsReauth), LastError: store.Ptr("provider_auth_failed")}); err != nil {
		t.Fatal(err)
	}
	_, body := r.get("/connect/api/accounts")
	var list connect.AccountsResponse
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	var entry connect.Entry
	for _, e := range list.Catalog {
		if e.ID == "smtpimap" {
			entry = e
		}
	}
	if entry.Availability != connect.Active || entry.Connect != connect.ConnectKindCredentials || entry.Label != "Other mail (SMTP and IMAP)" || entry.Capabilities.Calendar {
		t.Fatalf("catalog entry = %+v", entry)
	}
	var view connect.AccountView
	for _, v := range list.Accounts {
		if v.ID == a.ID {
			view = v
		}
	}
	// Its only action is a Reconnect that reopens the form, never an OAuth start.
	if len(view.Actions) != 1 || view.Actions[0].ID != connect.ActReconnect || !view.Actions[0].Form {
		t.Errorf("actions = %+v, want one form Reconnect", view.Actions)
	}
	if len(view.States) != 1 || view.States[0] != connect.StateNeedsReauth {
		t.Errorf("states = %v, want needs_reauth", view.States)
	}
	if cal := view.Capabilities[2]; cal.State != "unsupported" || len(cal.Actions) != 0 {
		t.Errorf("calendar capability = %+v", cal)
	}
	// Grant calendar is refused for it: there is no calendar over IMAP.
	res, _ := r.post("/connect/accounts/"+a.ID+"/grant-calendar", nil)
	if res.StatusCode != http.StatusConflict && res.StatusCode != http.StatusNotFound {
		t.Errorf("grant-calendar = %d, want a refusal", res.StatusCode)
	}
}

func TestSMTPIMAPOversizedFormIsRefused(t *testing.T) {
	r := newSMTPRig(t)
	f := r.form(aliceAddr, "alice-pw")
	f.Set("padding", strings.Repeat("x", 1<<20))
	res, _ := r.post(connect.SMTPIMAPPath, f)
	if res.StatusCode == http.StatusSeeOther || len(r.storedAccounts()) != 0 {
		t.Fatalf("an oversized form was accepted: %d, %d accounts", res.StatusCode, len(r.storedAccounts()))
	}
}
