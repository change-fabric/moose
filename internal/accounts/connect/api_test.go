package connect_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/connect/connecttest"
	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/webui"
)

var update = flag.Bool("update", false, "rewrite testdata/accounts/*.json from the API output")

// Provider sets the CI matrix runs (MOOSE_PROVIDERS): a Google-only deployment,
// and one with email.microsoft.enabled, both with fake adapters.
const (
	setGoogle    = "google"
	setMicrosoft = "google,microsoft"
	setSMTPIMAP  = "google,smtpimap"
)

func providerSet(t *testing.T) string {
	t.Helper()
	switch v := os.Getenv("MOOSE_PROVIDERS"); v {
	case "", setGoogle:
		return setGoogle
	case setMicrosoft:
		return setMicrosoft
	case setSMTPIMAP:
		return setSMTPIMAP
	default:
		t.Fatalf("MOOSE_PROVIDERS=%q, want %q, %q or %q", v, setGoogle, setMicrosoft, setSMTPIMAP)
		return ""
	}
}

func goldenName(set string) string {
	return filepath.Join("testdata", "accounts", strings.ReplaceAll(set, ",", "-")+".json")
}

const (
	msWorkUID     = "11111111-aaaa-bbbb-cccc-222222222222.33333333-dddd-eeee-ffff-444444444444"
	msPersonalUID = scopes.MicrosoftPersonalTenant + ".55555555-6666-7777-8888-999999999999"
)

// apiRig is the connect server with fake adapters (no network) over a seeded
// store, behind a real workspace session guard.
type apiRig struct {
	*rig
}

func newAPIRig(t *testing.T, set string, bundle bool) *apiRig {
	t.Helper()
	b, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "email.db"))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, codes: map[string]string{}}
	r.st = store.New(b)
	t.Cleanup(func() { _ = r.st.Close() })
	if r.seal, err = envelope.NewLocal([]byte(strings.Repeat("k", 32))); err != nil {
		t.Fatal(err)
	}
	r.approver = &fakeApprover{}
	r.initGuard()
	mux := http.NewServeMux()
	r.app = httptest.NewServer(mux)
	t.Cleanup(r.app.Close)
	r.approver.baseURL = r.app.URL

	adapters := []connect.Adapter{connecttest.Google("pat@example.com")}
	if set == setMicrosoft {
		adapters = append(adapters, connecttest.NewMicrosoft(connect.Profile{Address: "pat@contoso.example", ProviderUID: msWorkUID}))
	}
	deps := connect.Deps{
		Store: r.st, Seal: r.seal, Adapters: adapters, BaseURL: r.app.URL, InsecureCookies: true,
		Approver: r.approver, Auth: connect.SessionAuth{Guard: r.guard}, Guard: r.guard, ServiceSecret: r.secret, CalendarEnabled: true, Enables: nopEnables{},
	}
	if set == setSMTPIMAP {
		deps.SMTPIMAP = &connect.SMTPIMAPDeps{AllowedHost: func(h string) bool { return h == "mail.qa.test" }}
	}
	if bundle {
		if deps.Bundle, err = webui.Embedded(); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := connect.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	h := r.guard.Middleware(srv.Handler())
	mux.Handle(connect.Prefix, h)
	mux.Handle(connect.PagePath, h)
	jar, _ := cookiejar.New(nil)
	r.client = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r.login(owner)
	return &apiRig{r}
}

func (r *apiRig) put(a store.Account) store.Account {
	r.t.Helper()
	if a.Owner == "" {
		a.Owner = owner
	}
	if a.Provider == "" {
		a.Provider = store.ProviderGoogle
	}
	if a.ProviderUID == "" {
		a.ProviderUID = a.Address
	}
	if a.Status == "" {
		a.Status = store.StatusOK
	}
	a.HourlyCap = store.DefaultHourlyCap
	a.RefreshToken = []byte("sealed")
	if a.Scopes == nil {
		a.Scopes = []string{connect.ScopeReadonly, connect.ScopeCompose}
	}
	if err := r.st.CreateAccount(context.Background(), a); err != nil {
		r.t.Fatal(err)
	}
	return a
}

var epoch = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// seedAll stores one account for each state the workspace has to draw.
func (r *apiRig) seedAll() {
	calFull := scopes.Required(scopes.Google, scopes.Calendar, "")
	calPart := calFull[:1]
	grant := func(sc []string) map[string]store.ServiceGrant {
		return map[string]store.ServiceGrant{
			store.ServiceMail:     {Scopes: []string{connect.ScopeReadonly, connect.ScopeCompose}, GrantedAt: epoch},
			store.ServiceCalendar: {Scopes: sc, GrantedAt: epoch},
		}
	}
	last := epoch.Add(26 * time.Hour)
	r.put(store.Account{ID: "acct-sending", Address: "dana@gmail.example", Nickname: "dana", DisplayName: "Dana Whitfield",
		Color: "#4269b1", Pattern: "solid", SendEnabled: true, IsDefault: true, LastSyncAt: &last, Created: epoch,
		Scopes: append([]string{connect.ScopeReadonly, connect.ScopeCompose}, calFull...), Services: grant(calFull)})
	r.put(store.Account{ID: "acct-custom", Address: "studio@whitfield.example", Nickname: "studio", Color: "#3a6ea5", Pattern: "dots", Created: epoch.Add(time.Minute)})
	r.put(store.Account{ID: "acct-reauth", Address: "bookings@whitfield.example", Nickname: "bookings", Color: "#b34456", Pattern: "diagonal",
		Status: store.StatusNeedsReauth, LastError: "invalid_grant", Created: epoch.Add(2 * time.Minute)})
	r.put(store.Account{ID: "acct-nocompose", Address: "old@whitfield.example", Nickname: "old", Color: "#287f79", Pattern: "crosshatch",
		Scopes: []string{connect.ScopeReadonly}, Created: epoch.Add(3 * time.Minute)})
	r.put(store.Account{ID: "acct-partial-cal", Address: "cal@whitfield.example", Nickname: "cal", Color: "#a77c28", Pattern: "solid",
		Services: grant(calPart), Scopes: append([]string{connect.ScopeReadonly, connect.ScopeCompose}, calPart...), Created: epoch.Add(4 * time.Minute)})
	r.put(store.Account{ID: "acct-gone", Address: "hello@old-shop.example", Nickname: "shop", Color: "#64748b", Pattern: "dots",
		Status: store.StatusDisconnected, Created: epoch.Add(5 * time.Minute)})
	r.put(store.Account{ID: "acct-ms-work", Address: "pat@contoso.example", Nickname: "contoso", Provider: store.ProviderMicrosoft, ProviderUID: msWorkUID,
		Color: "#8253a6", Pattern: "diagonal", Caps: provider.Capabilities{ReadOnly: true}, Scopes: []string{"Mail.ReadWrite"}, Created: epoch.Add(6 * time.Minute)})
	r.put(store.Account{ID: "acct-ms-personal", Address: "pat@outlook.example", Nickname: "outlook", Provider: store.ProviderMicrosoft, ProviderUID: msPersonalUID,
		Color: "#b8638d", Pattern: "crosshatch", Scopes: []string{"Mail.ReadWrite", "Mail.Send"}, Created: epoch.Add(7 * time.Minute)})
}

// seedSMTPIMAP stores the SMTP and IMAP accounts the workspace has to draw: one
// that works and one whose login the server refused.
func (r *apiRig) seedSMTPIMAP() {
	r.put(store.Account{ID: "acct-smtpimap", Address: "alice@qa.test", Nickname: "alice", Provider: store.ProviderSMTPIMAP,
		Color: "#2f8f5b", Pattern: "dots", Created: epoch.Add(8 * time.Minute), Scopes: []string{}})
	r.put(store.Account{ID: "acct-smtpimap-reauth", Address: "bob@qa.test", Nickname: "bob", Provider: store.ProviderSMTPIMAP,
		Color: "#b34456", Pattern: "solid", Status: store.StatusNeedsReauth, LastError: "provider_auth_failed", Created: epoch.Add(9 * time.Minute), Scopes: []string{}})
}

// api sends one JSON API request. csrf puts the cookie's token in the header.
func (r *apiRig) api(method, path string, body any, hdr map[string]string) (*http.Response, []byte) {
	r.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, r.app.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func (r *apiRig) token() string { return r.csrf() }

// mutate sends a mutation with the header token.
func (r *apiRig) mutate(method, path string, body any) (*http.Response, []byte) {
	return r.api(method, path, body, map[string]string{connect.CSRFHeader: r.token()})
}

func (r *apiRig) list() connect.AccountsResponse {
	r.t.Helper()
	res, b := r.api("GET", "/connect/api/accounts", nil, nil)
	r.wantStatus(res, http.StatusOK)
	var out connect.AccountsResponse
	if err := json.Unmarshal(b, &out); err != nil {
		r.t.Fatalf("%v: %s", err, b)
	}
	return out
}

// TestAccountsAPIHidesDisconnectedAccount: a disconnected account keeps its row
// (seeded acct-gone, and acct-custom once disconnected through the API) but is
// absent from the list.
func TestAccountsAPIHidesDisconnectedAccount(t *testing.T) {
	r := newAPIRig(t, setMicrosoft, false)
	r.seedAll()
	has := func(id string) bool {
		for _, a := range r.list().Accounts {
			if a.ID == id {
				return true
			}
		}
		return false
	}
	if has("acct-gone") {
		t.Error("seeded disconnected account acct-gone is listed")
	}
	if !has("acct-custom") {
		t.Fatal("acct-custom missing before disconnect")
	}
	res, b := r.mutate("POST", "/connect/api/accounts/acct-custom/disconnect", map[string]string{"confirm": "studio@whitfield.example"})
	r.wantStatus(res, http.StatusOK)
	_ = b
	if has("acct-custom") {
		t.Error("acct-custom is still listed after disconnect")
	}
	if got := r.stored("acct-custom"); got.Status != store.StatusDisconnected || got.Nickname != "studio" {
		t.Errorf("the row did not survive disconnect: %+v", got)
	}
}

func (r *apiRig) view(id string) connect.AccountView {
	r.t.Helper()
	for _, a := range r.list().Accounts {
		if a.ID == id {
			return a
		}
	}
	r.t.Fatalf("no account %q in the list", id)
	return connect.AccountView{}
}

// goldenJSON is the API list with the per-session CSRF token pinned.
func (r *apiRig) goldenJSON() []byte {
	r.t.Helper()
	res, b := r.api("GET", "/connect/api/accounts", nil, nil)
	r.wantStatus(res, http.StatusOK)
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		r.t.Fatal(err)
	}
	if v["csrf"] == "" || v["csrf"] == nil {
		r.t.Fatal("list carries no csrf token")
	}
	v["csrf"] = "CSRF"
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		r.t.Fatal(err)
	}
	return append(out, '\n')
}

func checkGolden(t *testing.T, set string, got []byte) {
	t.Helper()
	name := goldenName(set)
	if *update {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	if !bytes.Equal(want, got) {
		t.Fatalf("%s differs from the API output; run `go test ./internal/accounts/connect -run TestAccountsAPI -update` and review the diff.\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

// TestAccountsAPIGolden pins GET /connect/api/accounts for the provider set the
// matrix leg runs (MOOSE_PROVIDERS). The vitest suite loads the same files, so
// the client is tested against what the server really sends.
func TestAccountsAPIGolden(t *testing.T) {
	sets := []string{providerSet(t)}
	if *update {
		sets = []string{setGoogle, setMicrosoft, setSMTPIMAP}
	}
	for _, set := range sets {
		r := newAPIRig(t, set, false)
		r.seedAll()
		if set == setSMTPIMAP {
			r.seedSMTPIMAP()
		}
		checkGolden(t, set, r.goldenJSON())
	}
}

// TestAccountsAPIMicrosoftEnabledFake: with email.microsoft.enabled (fake
// adapters) Microsoft is an active catalog row, and its accounts show ReadOnly
// send, the tenant kind, and admin consent help, with no Google wording.
func TestAccountsAPIMicrosoftEnabledFake(t *testing.T) {
	r := newAPIRig(t, setMicrosoft, false)
	r.seedAll()
	checkGolden(t, setMicrosoft, r.goldenJSON())
	list := r.list()

	var ms connect.Entry
	for _, e := range list.Catalog {
		if e.ID == "microsoft" {
			ms = e
		}
	}
	if ms.Availability != connect.Active {
		t.Fatalf("microsoft availability = %q with microsoft enabled", ms.Availability)
	}
	if _, ok := ms.State(connect.StateAdminConsent); !ok {
		t.Error("microsoft entry lacks admin consent help")
	}

	work, personal := r.view("acct-ms-work"), r.view("acct-ms-personal")
	send := func(a connect.AccountView) connect.CapabilityView { return a.Capabilities[1] }
	if send(work).State != "read_only" || len(send(work).Actions) != 0 {
		t.Errorf("read-only microsoft send = %+v, want read_only with no action", send(work))
	}
	hasState := func(a connect.AccountView, id string) bool {
		for _, s := range a.States {
			if s == id {
				return true
			}
		}
		return false
	}
	if !hasState(work, connect.StateWorkTenant) || !hasState(work, connect.StateSendReadOnly) {
		t.Errorf("work account states = %v", work.States)
	}
	if !hasState(personal, connect.StatePersonal) || hasState(personal, connect.StateWorkTenant) {
		t.Errorf("personal account states = %v", personal.States)
	}
	if send(personal).State != "off" || len(send(personal).Actions) != 1 || send(personal).Actions[0].ID != connect.ActEnableSend {
		t.Errorf("ordinary microsoft account send = %+v, want off with Enable sending", send(personal))
	}
	// D5b: nothing the API says about a Microsoft account names Google.
	for _, a := range []connect.AccountView{work, personal} {
		b, _ := json.Marshal(a)
		if s := strings.ToLower(string(b)); strings.Contains(s, "google") || strings.Contains(s, "gmail") {
			t.Errorf("microsoft account %s mentions Google: %s", a.ID, b)
		}
	}
}

// TestAccountsAPIGoogleOnlyShowsMicrosoftOff: on a Google-only deployment the
// Microsoft catalog row is coming soon, and a Microsoft account stored earlier
// reports the provider as turned off instead of offering actions.
func TestAccountsAPIGoogleOnlyShowsMicrosoftOff(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	list := r.list()
	for _, e := range list.Catalog {
		if e.ID == "microsoft" && e.Availability != connect.ComingSoon {
			t.Errorf("microsoft availability = %q on a google-only deployment", e.Availability)
		}
	}
	a := r.view("acct-ms-work")
	if a.Status != store.StatusProviderDisabled {
		t.Fatalf("status = %q", a.Status)
	}
	for _, c := range a.Capabilities {
		if c.State != "off" || len(c.Actions) != 0 {
			t.Errorf("capability %s = %+v on a turned-off provider", c.ID, c)
		}
	}
	if len(a.Actions) != 0 {
		t.Errorf("turned-off provider offers %+v", a.Actions)
	}
}

func TestAccountsAPIRequiresCSRFHeader(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	tok := r.token()
	path := "/connect/api/accounts/acct-sending/disable-send"
	stillOn := func() {
		t.Helper()
		if r.view("acct-sending").Capabilities[1].State != "on" {
			t.Fatal("send was turned off by a refused request")
		}
	}
	cases := map[string]map[string]string{
		"no header":        {},
		"wrong header":     {connect.CSRFHeader: tok + "x"},
		"empty header":     {connect.CSRFHeader: ""},
		"foreign origin":   {connect.CSRFHeader: tok, "Origin": "https://evil.example"},
		"cross-site fetch": {connect.CSRFHeader: tok, "Sec-Fetch-Site": "cross-site"},
	}
	for name, hdr := range cases {
		res, b := r.api("POST", path, nil, hdr)
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), `"code":"csrf"`) {
			t.Errorf("%s: %d %s, want 403 csrf", name, res.StatusCode, b)
		}
		stillOn()
	}
	// The form-field token that protects the HTML forms is not accepted here.
	req, _ := http.NewRequest("POST", r.app.URL+path, strings.NewReader(url.Values{"csrf": {tok}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res, err := r.client.Do(req); err != nil || res.StatusCode != http.StatusForbidden {
		t.Errorf("form-field token on the API: %v %v, want 403", res, err)
	}
	stillOn()

	// Same-origin with the header works and returns the updated account.
	res, b := r.api("POST", path, nil, map[string]string{connect.CSRFHeader: tok, "Origin": r.app.URL})
	r.wantStatus(res, http.StatusOK)
	var out connect.ActionResponse
	if err := json.Unmarshal(b, &out); err != nil || out.Account == nil || out.Account.Capabilities[1].State != "off" {
		t.Fatalf("disable-send = %s (%v)", b, err)
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", res.Header.Get("Cache-Control"))
	}

	// No session: 401 with the sign-in link, for reads and writes.
	r.logout()
	for _, c := range []struct{ m, p string }{{"GET", "/connect/api/accounts"}, {"POST", path}, {"PATCH", "/connect/api/accounts/acct-sending/color"}} {
		res, b := r.api(c.m, c.p, nil, map[string]string{connect.CSRFHeader: tok})
		var e connect.APIError
		if res.StatusCode != http.StatusUnauthorized || json.Unmarshal(b, &e) != nil || e.Error.Code != "signed_out" || e.Error.Action == nil || e.Error.Action.Href != connect.LoginPath {
			t.Errorf("%s %s without a session = %d %s", c.m, c.p, res.StatusCode, b)
		}
		if strings.Contains(string(b), "dana@gmail.example") {
			t.Errorf("%s %s leaked account data", c.m, c.p)
		}
	}
}

func (r *apiRig) stored(id string) store.Account {
	r.t.Helper()
	a, err := r.st.GetAccount(context.Background(), owner, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

func TestColorPatchRejectsInvalidHex(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	path := "/connect/api/accounts/acct-custom/color"
	before := r.stored("acct-custom")
	bad := []any{
		map[string]string{"hex": ""},
		map[string]string{"hex": "#12"},
		map[string]string{"hex": "3a6ea5"},
		map[string]string{"hex": "#3a6ea"},
		map[string]string{"hex": "#3a6ea5f"},
		map[string]string{"hex": "#ggg000"},
		map[string]string{"hex": "red"},
		map[string]string{"hex": "#3a6ea5;background:url(//evil.example)"},
		map[string]string{"hex": "#3a6ea5\n"},
		map[string]string{"hex": "rgb(1,2,3)"},
		map[string]string{"preset": "Chartreuse"},
		map[string]string{"preset": "Teal", "hex": "#3a6ea5"},
		map[string]string{"hex": "#3a6ea5", "pattern": "dots"},
		map[string]any{"hex": 7},
	}
	for _, body := range bad {
		res, b := r.mutate("PATCH", path, body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("PATCH %v = %d %s, want 400", body, res.StatusCode, b)
		}
		if got := r.stored("acct-custom"); got.Color != before.Color || got.Pattern != before.Pattern {
			t.Fatalf("PATCH %v changed the stored colour to %q/%q", body, got.Color, got.Pattern)
		}
	}
	// A short hex message names the format.
	_, b := r.mutate("PATCH", path, map[string]string{"hex": "#12"})
	if !strings.Contains(string(b), "Enter a color like #3A6EA5.") {
		t.Errorf("error = %s", b)
	}

	// Valid: any case is stored lowercase, the pattern is untouched, and the
	// colour is named Custom unless it is a preset.
	res, b := r.mutate("PATCH", path, map[string]string{"hex": "#ABCDEF"})
	r.wantStatus(res, http.StatusOK)
	var out connect.ActionResponse
	if err := json.Unmarshal(b, &out); err != nil || out.Account == nil || out.Account.Color.Hex != "#abcdef" || out.Account.Color.Name != "Custom" || out.Account.Color.Preset {
		t.Fatalf("custom colour answer = %s (%v)", b, err)
	}
	if got := r.stored("acct-custom"); got.Color != "#abcdef" || got.Pattern != before.Pattern {
		t.Errorf("stored %q/%q", got.Color, got.Pattern)
	}
	res, b = r.mutate("PATCH", path, map[string]string{"preset": "teal"})
	r.wantStatus(res, http.StatusOK)
	if err := json.Unmarshal(b, &out); err != nil || out.Account.Color.Hex != "#287f79" || out.Account.Color.Name != "Teal" || !out.Account.Color.Preset {
		t.Fatalf("preset answer = %s (%v)", b, err)
	}
	// Another owner's account is not found, not editable.
	other := r.put(store.Account{ID: "acct-other", Owner: "someone-else", Address: "x@else.example", Nickname: "x", Color: "#4269b1", Pattern: "solid", Created: epoch})
	if res, _ := r.mutate("PATCH", "/connect/api/accounts/"+other.ID+"/color", map[string]string{"hex": "#000000"}); res.StatusCode != http.StatusNotFound {
		t.Errorf("another owner's account = %d, want 404", res.StatusCode)
	}
}

func TestConnectGoogleServesShell(t *testing.T) {
	for _, set := range []string{setGoogle, setMicrosoft} {
		r := newAPIRig(t, set, true)
		r.seedAll()
		res, body := r.get(connect.PagePath)
		r.wantStatus(res, http.StatusOK)
		if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("content type %q", ct)
		}
		if !strings.Contains(body, `<div id="root">`) || !strings.Contains(body, `<script type="module" src="/assets/`) {
			t.Errorf("not the shell:\n%s", body)
		}
		if strings.Contains(body, "dana@gmail.example") || strings.Contains(body, "csrf") {
			t.Error("the shell page embeds account data or a token; both come from the API")
		}
		csp := res.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") {
			t.Errorf("CSP = %q", csp)
		}
		// Connect answers a form post with a redirect to the provider, and
		// form-action covers redirects, so each provider origin is allowed.
		wantOrigins := []string{"https://accounts.google.com"}
		if set == setMicrosoft {
			// A personal account's sign-in hint redirects on to login.live.com.
			wantOrigins = append(wantOrigins, "https://login.microsoftonline.com", "https://login.live.com")
		}
		for _, o := range wantOrigins {
			if !strings.Contains(csp, "form-action 'self'") || !strings.Contains(csp, o) {
				t.Errorf("%s: CSP %q does not allow forms to redirect to %s", set, csp, o)
			}
		}
		if set == setGoogle && (strings.Contains(csp, "microsoftonline") || strings.Contains(csp, "live.com")) {
			t.Errorf("google-only CSP names microsoft: %q", csp)
		}
		if res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q", res.Header.Get("Cache-Control"))
		}
		var csrf *http.Cookie
		for _, c := range res.Cookies() {
			if c.Name == "moose_csrf" && c.MaxAge > 0 {
				csrf = c
			}
		}
		if csrf == nil || csrf.Path != "/" {
			t.Errorf("csrf cookie = %+v, want Path=/ so the API sees it", csrf)
		}

		// No session: sign-in, never the shell.
		r.logout()
		res, _ = r.get(connect.PagePath)
		if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != connect.LoginPath {
			t.Errorf("signed out: %d %q", res.StatusCode, res.Header.Get("Location"))
		}
	}
}

func TestAccountsAPIActions(t *testing.T) {
	r := newAPIRig(t, setMicrosoft, false)
	r.seedAll()
	base := "/connect/api/accounts/"

	// enable-send returns the approval URL the approver made, on this origin only.
	res, b := r.mutate("POST", base+"acct-custom/enable-send", nil)
	r.wantStatus(res, http.StatusOK)
	var out connect.ActionResponse
	if err := json.Unmarshal(b, &out); err != nil || !strings.HasPrefix(out.ApprovalURL, r.app.URL+"/approve/r/") {
		t.Fatalf("enable-send = %s (%v)", b, err)
	}
	r.approver.url = "https://evil.example/approve/r/x"
	res, b = r.mutate("POST", base+"acct-ms-personal/enable-send", nil)
	if res.StatusCode != http.StatusBadGateway || strings.Contains(string(b), "evil.example") {
		t.Errorf("foreign approval url = %d %s, want 502 without the url", res.StatusCode, b)
	}
	r.approver.url = ""
	if res, _ = r.mutate("POST", base+"acct-reauth/enable-send", nil); res.StatusCode != http.StatusConflict {
		t.Errorf("enable-send on an account that needs reconnect = %d, want 409", res.StatusCode)
	}

	// grant-calendar returns the provider's consent URL, bound to a stored attempt.
	res, b = r.mutate("POST", base+"acct-custom/grant-calendar", nil)
	r.wantStatus(res, http.StatusOK)
	if err := json.Unmarshal(b, &out); err != nil || !strings.HasPrefix(out.RedirectURL, "https://accounts.google.com/") || !strings.Contains(out.RedirectURL, "code_challenge=") {
		t.Fatalf("grant-calendar = %s (%v)", b, err)
	}
	res, b = r.mutate("POST", base+"acct-ms-personal/grant-calendar", nil)
	r.wantStatus(res, http.StatusOK)
	if err := json.Unmarshal(b, &out); err != nil || !strings.HasPrefix(out.RedirectURL, "https://login.microsoftonline.com/") {
		t.Fatalf("microsoft grant-calendar = %s (%v)", b, err)
	}

	// disconnect needs the typed address.
	res, b = r.mutate("POST", base+"acct-custom/disconnect", map[string]string{"confirm": "wrong@example.com"})
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), "confirm_mismatch") || r.stored("acct-custom").Status != store.StatusOK {
		t.Fatalf("disconnect with the wrong address = %d %s", res.StatusCode, b)
	}
	res, b = r.mutate("POST", base+"acct-custom/disconnect", map[string]string{"confirm": " Studio@Whitfield.example "})
	r.wantStatus(res, http.StatusOK)
	if err := json.Unmarshal(b, &out); err != nil || out.Account.Status != store.StatusDisconnected || out.Account.CanDisconnect {
		t.Fatalf("disconnect = %s (%v)", b, err)
	}
	if got := r.stored("acct-custom"); got.Status != store.StatusDisconnected || got.SendEnabled {
		t.Errorf("stored after disconnect = %+v", got)
	}

	// Unknown JSON fields are refused.
	res, _ = r.mutate("POST", base+"acct-sending/disconnect", map[string]string{"confirm": "dana@gmail.example", "extra": "x"})
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown field = %d, want 400", res.StatusCode)
	}
}

// TestAccountsAPIFailsClosedWhenRevocationUnreachable: an unanswerable
// revocation check returns 401 and no account data.
func TestAccountsAPIFailsClosedWhenRevocationUnreachable(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	tok := r.token()
	r.revs.down.Store(true)
	for _, c := range []struct{ m, p string }{{"GET", "/connect/api/accounts"}, {"POST", "/connect/api/accounts/acct-sending/disable-send"}} {
		res, b := r.api(c.m, c.p, nil, map[string]string{connect.CSRFHeader: tok})
		if res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), "session_unverifiable") || strings.Contains(string(b), "gmail.example") {
			t.Errorf("%s with the check down = %d %s", c.m, res.StatusCode, b)
		}
	}
	if r.stored("acct-sending").SendEnabled != true {
		t.Error("a mutation went through with the revocation check down")
	}
}

// TestConnectGoogleFallsBackToGoPageWithoutBundle: with no bundle wired the
// server-rendered page answers, so dev setups and bookmarks keep working.
func TestConnectGoogleFallsBackToGoPageWithoutBundle(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	res, body := r.get(connect.PagePath)
	r.wantStatus(res, http.StatusOK)
	if !strings.Contains(body, "Connected accounts") || !strings.Contains(body, "dana@gmail.example") || strings.Contains(body, `<div id="root">`) {
		t.Fatalf("fallback page is not the Go page:\n%s", body)
	}
}

// TestFormAndAPIAgreeOnRefusalsAndEffects: the same action through the form and
// through the API is refused or applied the same way.
func TestFormAndAPIAgreeOnRefusalsAndEffects(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	// Disconnect with a wrong address: refused by both, nothing changed.
	res, _ := r.post("/connect/accounts/acct-custom/disconnect", url.Values{"confirm": {"nope"}})
	apiRes, _ := r.mutate("POST", "/connect/api/accounts/acct-custom/disconnect", map[string]string{"confirm": "nope"})
	if res.StatusCode != http.StatusBadRequest || apiRes.StatusCode != http.StatusBadRequest || r.stored("acct-custom").Status != store.StatusOK {
		t.Fatalf("wrong address: form %d, api %d", res.StatusCode, apiRes.StatusCode)
	}
	// Enable send on an account that needs reconnect: 409 on both.
	res, _ = r.post("/connect/accounts/acct-reauth/enable-send", nil)
	apiRes, _ = r.mutate("POST", "/connect/api/accounts/acct-reauth/enable-send", nil)
	if res.StatusCode != http.StatusConflict || apiRes.StatusCode != http.StatusConflict {
		t.Fatalf("not ready: form %d, api %d", res.StatusCode, apiRes.StatusCode)
	}
	// Another owner's account: 404 on both.
	r.put(store.Account{ID: "acct-other", Owner: "someone-else", Address: "x@else.example", Nickname: "x", Color: "#4269b1", Pattern: "solid", Created: epoch})
	res, _ = r.post("/connect/accounts/acct-other/disable-send", nil)
	apiRes, _ = r.mutate("POST", "/connect/api/accounts/acct-other/disable-send", nil)
	if res.StatusCode != http.StatusNotFound || apiRes.StatusCode != http.StatusNotFound {
		t.Fatalf("other owner: form %d, api %d", res.StatusCode, apiRes.StatusCode)
	}
	// Disable send: both turn it off.
	res, _ = r.post("/connect/accounts/acct-sending/disable-send", nil)
	if res.StatusCode != http.StatusSeeOther || r.stored("acct-sending").SendEnabled {
		t.Fatalf("form disable-send = %d", res.StatusCode)
	}
}

func TestSignatureSaveClearAndLimits(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	path := "/connect/api/accounts/acct-custom/signature"

	// Saving trims trailing space, keeps lines, and answers with the account.
	res, b := r.mutate("PUT", path, map[string]string{"signature": "Pat Doe  \r\nACME <ops>\n\n"})
	r.wantStatus(res, http.StatusOK)
	var out connect.ActionResponse
	if err := json.Unmarshal(b, &out); err != nil || out.Account == nil || out.Account.Signature != "Pat Doe\nACME <ops>" {
		t.Fatalf("save answer = %s (%v)", b, err)
	}
	if got := r.stored("acct-custom").Signature; got != "Pat Doe\nACME <ops>" {
		t.Fatalf("stored = %q", got)
	}
	if v := r.view("acct-custom"); v.Signature != "Pat Doe\nACME <ops>" {
		t.Errorf("list view signature = %q", v.Signature)
	}

	// Over the cap, control characters, a missing field, unknown fields, a
	// wrong type: all 400, and the stored value stays.
	long := strings.Repeat("é", store.MaxSignatureRunes+1)
	for _, body := range []any{
		map[string]string{"signature": long},
		map[string]string{"signature": "a\x00b"},
		map[string]string{"signature": "a\x1b[31m"},
		map[string]any{},
		map[string]any{"signature": "x", "html": "<b>"},
		map[string]any{"signature": 7},
	} {
		res, b := r.mutate("PUT", path, body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("PUT %.60v = %d %s, want 400", body, res.StatusCode, b)
		}
		if got := r.stored("acct-custom").Signature; got != "Pat Doe\nACME <ops>" {
			t.Fatalf("a refused PUT changed the signature to %q", got)
		}
	}
	// Exactly at the cap is fine, even with multi-byte characters.
	res, _ = r.mutate("PUT", path, map[string]string{"signature": strings.Repeat("é", store.MaxSignatureRunes)})
	r.wantStatus(res, http.StatusOK)

	// An empty signature clears it.
	res, _ = r.mutate("PUT", path, map[string]string{"signature": ""})
	r.wantStatus(res, http.StatusOK)
	if got := r.stored("acct-custom").Signature; got != "" {
		t.Errorf("cleared signature = %q", got)
	}

	// Without the CSRF header nothing changes.
	res, b = r.api("PUT", path, map[string]string{"signature": "x"}, nil)
	if res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), `"code":"csrf"`) {
		t.Errorf("no csrf: %d %s", res.StatusCode, b)
	}
	// Another owner's account is not found.
	other := r.put(store.Account{ID: "acct-other", Owner: "someone-else", Address: "x@else.example", Nickname: "x", Created: epoch})
	if res, _ := r.mutate("PUT", "/connect/api/accounts/"+other.ID+"/signature", map[string]string{"signature": "x"}); res.StatusCode != http.StatusNotFound {
		t.Errorf("another owner's account = %d, want 404", res.StatusCode)
	}
}
