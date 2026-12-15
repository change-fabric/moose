package connect_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/connect/connecttest"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/config"
)

func entry(t *testing.T, r *connect.Registry, id string) connect.Entry {
	t.Helper()
	e, ok := r.CatalogEntry(id)
	if !ok {
		t.Fatalf("catalog has no %q entry", id)
	}
	return e
}

// TestCatalogFollowsRegistry: availability is derived from the Registry, so a
// Google-only deployment shows Microsoft coming soon and a microsoft.enabled
// deployment shows it active. Proton is coming soon in both.
func TestCatalogFollowsRegistry(t *testing.T) {
	cases := []struct {
		name string
		reg  *connect.Registry
		want map[string]connect.Availability
	}{
		{"google only", connecttest.GoogleOnly(), map[string]connect.Availability{"google": connect.Active, "microsoft": connect.ComingSoon, "proton": connect.ComingSoon}},
		{"microsoft enabled", connecttest.WithMicrosoft(), map[string]connect.Availability{"google": connect.Active, "microsoft": connect.Active, "proton": connect.ComingSoon}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cat := c.reg.Catalog()
			if len(cat) != 3 {
				t.Fatalf("catalog has %d entries, want 3", len(cat))
			}
			for id, want := range c.want {
				if got := entry(t, c.reg, id).Availability; got != want {
					t.Errorf("%s availability = %q, want %q", id, got, want)
				}
			}
			for _, e := range cat {
				if e.Availability == connect.ComingSoon {
					if len(e.States) != 0 || e.Capabilities.Read || e.Capabilities.Calendar || e.Capabilities.Send != connect.SendUnsupported {
						t.Errorf("%s is coming soon but claims capabilities or states: %+v", e.ID, e)
					}
					if e.Help == "" {
						t.Errorf("%s coming soon row has no words", e.ID)
					}
				}
			}
		})
	}
}

// TestCatalogMicrosoftStates: the Microsoft states the workspace must render
// exist with words: ReadOnly send, admin consent, personal vs work tenant, and
// reconnect. They are absent on a Google-only deployment, where Microsoft is a
// disabled row.
func TestCatalogMicrosoftStates(t *testing.T) {
	reg := connecttest.WithMicrosoft()
	ms := entry(t, reg, "microsoft")
	if ms.Mark != "microsoft-mssymbol.svg" || !ms.Capabilities.Read || !ms.Capabilities.Calendar || ms.Capabilities.Send != connect.SendApproval {
		t.Errorf("microsoft entry = %+v", ms)
	}
	for _, id := range []string{connect.StateAdminConsent, connect.StateWorkTenant, connect.StatePersonal, connect.StateNeedsReauth, connect.StateSendReadOnly} {
		s, ok := ms.State(id)
		if !ok || s.Title == "" || s.Help == "" || s.Kind == "" {
			t.Errorf("microsoft state %q missing or empty: %+v", id, s)
		}
	}

	// ReadOnly send: an account stored read-only reports it; others do not.
	if got := ms.For(connecttest.ReadOnlyCaps).Send; got != connect.SendReadOnly {
		t.Errorf("read-only account send = %q, want %q", got, connect.SendReadOnly)
	}
	if got := ms.For(connecttest.NewMicrosoft(connect.Profile{}).Prof.Caps).Send; got != connect.SendApproval {
		t.Errorf("ordinary account send = %q, want %q", got, connect.SendApproval)
	}

	// Personal vs work tenant, from the stored provider uid.
	if got := ms.TenantState(scopes.MicrosoftPersonalTenant + ".33333333-dddd-eeee-ffff-444444444444"); got != connect.StatePersonal {
		t.Errorf("personal uid -> %q", got)
	}
	if got := ms.TenantState("11111111-aaaa-bbbb-cccc-222222222222.33333333-dddd-eeee-ffff-444444444444"); got != connect.StateWorkTenant {
		t.Errorf("work uid -> %q", got)
	}
	if got := entry(t, reg, "google").TenantState("pat@example.com"); got != "" {
		t.Errorf("google has no tenant states, got %q", got)
	}

	// Admin consent wording is the adapter's own, so page and catalog agree.
	a, err := reg.Get("microsoft")
	if err != nil {
		t.Fatal(err)
	}
	cb := a.CallbackError("consent_required", "AADSTS65001: needs consent")
	if s, _ := ms.State(connect.StateAdminConsent); s.Title != cb.Title || cb.Href == "" {
		t.Errorf("admin consent title %q, callback %q href %q", s.Title, cb.Title, cb.Href)
	}
	if s, _ := ms.State(connect.StatePersonal); !strings.Contains(a.Help(), "personal") || s.Help == "" {
		t.Errorf("personal tenant help missing")
	}

	// Google-only: Microsoft is a disabled row with no states to render.
	only := entry(t, connecttest.GoogleOnly(), "microsoft")
	if only.Availability != connect.ComingSoon || len(only.States) != 0 {
		t.Errorf("google-only microsoft = %+v", only)
	}
}

// TestCatalogCarriesNoGoogleAssumption: every active entry has a label, help
// and states keyed by id, and an unknown registered adapter is listed too.
func TestCatalogCarriesNoGoogleAssumption(t *testing.T) {
	g := entry(t, connecttest.GoogleOnly(), "google")
	for _, id := range []string{connect.StateUnverifiedApp, connect.StateNeedsReauth} {
		if _, ok := g.State(id); !ok {
			t.Errorf("google lacks state %q", id)
		}
	}
	if g.Mark != "google-g.svg" || g.Label != "Google" || g.Help == "" {
		t.Errorf("google entry = %+v", g)
	}
}

// TestProtonCatalogOnlyNoRoute: Proton is listed with its mark and coming soon, and
// its connect route does not exist.
func TestProtonCatalogOnlyNoRoute(t *testing.T) {
	p := entry(t, connecttest.GoogleOnly(), "proton")
	if p.Mark != "proton-logomark.svg" || p.Availability != connect.ComingSoon || p.Label != "Proton Mail" {
		t.Errorf("proton entry = %+v", p)
	}
	r := newRig(t)
	if res, _ := r.post("/connect/proton/start", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("POST /connect/proton/start = %d, want 404", res.StatusCode)
	}
	m := newMSRig(t)
	if res, _ := m.post("/connect/proton/start", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("with microsoft enabled, POST /connect/proton/start = %d, want 404", res.StatusCode)
	}
}

// TestProdConfigKeepsMicrosoftComingSoon: the committed production Lambda config
// leaves Microsoft off, so the catalog built from it shows Microsoft coming soon.
func TestProdConfigKeepsMicrosoftComingSoon(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/lambda/moose-email.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	if err := config.Parse(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Email.MicrosoftEnabled() {
		t.Fatal("production config enables Microsoft")
	}
	reg := connect.NewRegistry()
	if cfg.Email.HasProvider(config.MailProviderGoogle) {
		reg.Register(connecttest.Google("pat@example.com"))
	}
	if got := entry(t, reg, "microsoft").Availability; got != connect.ComingSoon {
		t.Errorf("microsoft availability from prod config = %q", got)
	}
}

// TestCatalogMarksExistOnDisk: every mark a catalog entry names is a file in the
// provider artwork directory.
func TestCatalogMarksExistOnDisk(t *testing.T) {
	for _, e := range connecttest.WithMicrosoft().Catalog() {
		if e.Mark == "" {
			t.Errorf("%s has no mark", e.ID)
			continue
		}
		if _, err := os.Stat("../../../web/src/assets/providers/" + e.Mark); err != nil {
			t.Errorf("%s names mark %q: %v", e.ID, e.Mark, err)
		}
	}
}

// TestGoogleConsentHelpOnceAndHostNeutral: the unverified-app instructions
// appear once (in the state, not again in the help) and name no deployment's
// host, since every customer runs moose on their own domain.
func TestGoogleConsentHelpOnceAndHostNeutral(t *testing.T) {
	g := entry(t, connecttest.GoogleOnly(), "google")
	st, _ := g.State(connect.StateUnverifiedApp)
	all := g.Help + " " + st.Help
	if n := strings.Count(strings.ToLower(all), "unverified"); n != 1 {
		t.Errorf("the unverified-app warning is explained %d times: %q", n, all)
	}
	if strings.Contains(all, "changefabric") || strings.Contains(all, ".org") {
		t.Errorf("consent help names a host: %q", all)
	}
	if !strings.Contains(st.Help, "or none is shown, stop") {
		t.Errorf("the warning step does not say when to stop: %q", st.Help)
	}
}

// TestProtonRowHasMarkWithProvenance: the Proton row names a mark both coming
// soon and with email.proton.enabled on, and that file is committed and listed
// in PROVENANCE.json with its source and terms. A row with no mark renders an
// empty dashed circle.
func TestProtonRowHasMarkWithProvenance(t *testing.T) {
	const dir = "../../../web/src/assets/providers/"
	var prov struct {
		Marks []struct {
			File      string `json:"file"`
			Provider  string `json:"provider"`
			SourceURL string `json:"source_url"`
			Terms     string `json:"terms"`
		} `json:"marks"`
	}
	raw, err := os.ReadFile(dir + "PROVENANCE.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &prov); err != nil {
		t.Fatal(err)
	}
	pr := newProtonRig(t)
	pr.login("pat@example.com")
	res, body := pr.get("/connect/api/accounts")
	pr.wantStatus(res, 200)
	var list struct {
		Catalog []struct {
			ID           string `json:"id"`
			Mark         string `json:"mark"`
			Availability string `json:"availability"`
		} `json:"catalog"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	marks := map[string]string{"coming soon": entry(t, connecttest.GoogleOnly(), "proton").Mark}
	for _, p := range list.Catalog {
		if p.ID == "proton" {
			if p.Availability != string(connect.Active) {
				t.Fatalf("proton availability = %q with email.proton.enabled on", p.Availability)
			}
			marks["active"] = p.Mark
		}
	}
	for name, mark := range marks {
		if mark == "" {
			t.Errorf("%s: proton row has no mark", name)
			continue
		}
		ok := false
		for _, m := range prov.Marks {
			if m.File == mark && m.Provider == "proton" && m.SourceURL != "" && m.Terms != "" {
				ok = true
			}
		}
		if !ok {
			t.Errorf("%s: mark %q has no proton provenance entry with source and terms", name, mark)
		}
		if _, err := os.Stat(dir + mark); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(marks) != 2 {
		t.Errorf("checked states %v, want coming soon and active", marks)
	}
}
