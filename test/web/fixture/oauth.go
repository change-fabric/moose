package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/connect"
	mail "github.com/change-fabric/moose/internal/email/provider"
)

// fakeProvider plays a provider's authorize and token endpoints, so the
// connect flow runs its real redirect, state check, PKCE and code exchange.
// The account it signs in as is set by POST /__fixture/oauth/next; the access
// token it issues is that address, which the fixture's adapters read back as
// the profile.
type fakeProvider struct {
	mu   sync.Mutex
	next map[string]nextSignIn // by provider
}

type nextSignIn struct {
	Address string
	Deny    bool
	// Without drops every requested scope containing it, as unticking does.
	Without string
}

// code is what an authorization code carries from authorize to token.
type code struct {
	Address   string `json:"a"`
	Scope     string `json:"s"`
	Challenge string `json:"c"`
}

func defaultAddress(provider string) string {
	if provider == connect.ProviderMicrosoft {
		return "new@contoso.example"
	}
	return "new@example.com"
}

func (p *fakeProvider) take(provider string) nextSignIn {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, ok := p.next[provider]
	delete(p.next, provider)
	if !ok || n.Address == "" {
		n.Address = defaultAddress(provider)
	}
	return n
}

func (p *fakeProvider) set(provider string, n nextSignIn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next == nil {
		p.next = map[string]nextSignIn{}
	}
	p.next[provider] = n
}

// authOrigins is where the browser meets each fake provider's authorize page,
// by provider. Empty means the stack's own origin. Real providers are always
// another origin, which is what the workspace's form-action policy is about, so
// the browser tests serve them on -provider-listen.
type authOrigins map[string]string

// providerOrigins gives Google and Microsoft an https origin each on one port.
func providerOrigins(port string) authOrigins {
	return authOrigins{connect.ProviderGoogle: "https://localhost:" + port, connect.ProviderMicrosoft: "https://127.0.0.1:" + port}
}

// fakeEndpoint keeps the token exchange, which is server to server, on origin.
func fakeEndpoint(origin string, auth authOrigins, provider string) oauth2.Endpoint {
	path := "/__fixture/oauth/" + provider
	page := origin
	if o := auth[provider]; o != "" {
		page = o
	}
	return oauth2.Endpoint{AuthURL: page + path + "/authorize", TokenURL: origin + path + "/token", AuthStyle: oauth2.AuthStyleInParams}
}

func (p *fakeProvider) routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /__fixture/oauth/next", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		p.set(q.Get("provider"), nextSignIn{Address: q.Get("address"), Deny: boolParam(q.Get("deny"), false), Without: q.Get("without")})
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/oauth/{provider}/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		back, err := url.Parse(q.Get("redirect_uri"))
		if err != nil || q.Get("state") == "" || q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "authorize needs redirect_uri, state and an S256 PKCE challenge", http.StatusBadRequest)
			return
		}
		n := p.take(r.PathValue("provider"))
		out := url.Values{"state": {q.Get("state")}}
		if n.Deny {
			out.Set("error", "access_denied")
		} else {
			raw, _ := json.Marshal(code{Address: n.Address, Scope: untick(q.Get("scope"), n.Without), Challenge: q.Get("code_challenge")})
			out.Set("code", base64.RawURLEncoding.EncodeToString(raw))
		}
		back.RawQuery = out.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /__fixture/oauth/{provider}/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
			return
		}
		raw, err := base64.RawURLEncoding.DecodeString(r.PostForm.Get("code"))
		var c code
		if err != nil || json.Unmarshal(raw, &c) != nil || !verifies(r.PostForm.Get("code_verifier"), c.Challenge) {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": c.Address, "refresh_token": "refresh-" + c.Address,
			"token_type": "Bearer", "expires_in": 3600, "scope": c.Scope,
		})
	})
}

// noGmailDomain marks a fake Google account with no Gmail.
const noGmailDomain = "@nogmail.example"

// untick removes the scopes that contain without.
func untick(scope, without string) string {
	if without == "" {
		return scope
	}
	var kept []string
	for _, s := range strings.Fields(scope) {
		if !strings.Contains(s, without) {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, " ")
}

// fakeGoogle is the Google adapter pointed at the fake provider.
func fakeGoogle(origin string, auth authOrigins) connect.Adapter {
	cfg := connect.GoogleConfig("fake-google-client", "fake-google-secret", origin)
	cfg.Endpoint = fakeEndpoint(origin, auth, connect.ProviderGoogle)
	return connect.NewGoogleAdapter(cfg, func(_ context.Context, ts oauth2.TokenSource) (connect.Profile, error) {
		t, err := ts.Token()
		if err != nil {
			return connect.Profile{}, err
		}
		if strings.HasSuffix(t.AccessToken, noGmailDomain) {
			return connect.Profile{}, mail.ErrNoMailbox
		}
		return connect.Profile{Address: t.AccessToken}, nil
	})
}

// fakeGoogleCalendar is the calendar-only Google adapter pointed at the fake
// provider, which answers on Google's endpoints and callback. Its identity is
// the token's address, lowercased, as a primary calendar id would be.
func fakeGoogleCalendar(origin string, auth authOrigins) connect.Adapter {
	cfg := connect.GoogleConfig("fake-google-client", "fake-google-secret", origin)
	cfg.Endpoint = fakeEndpoint(origin, auth, connect.ProviderGoogle)
	return connect.NewGoogleCalendarAdapter(cfg, func(_ context.Context, ts oauth2.TokenSource) (connect.Profile, error) {
		t, err := ts.Token()
		if err != nil {
			return connect.Profile{}, err
		}
		id := strings.ToLower(t.AccessToken)
		return connect.Profile{Address: id, ProviderUID: id}, nil
	})
}

// fakeMicrosoft is the Microsoft adapter pointed at the fake provider. Its
// profile is the token's address, with a stable work-tenant uid.
type fakeMicrosoft struct{ *connect.MicrosoftAdapter }

func newFakeMicrosoft(origin string, auth authOrigins) fakeMicrosoft {
	cfg := connect.MicrosoftConfig("fake-ms-client", "fake-ms-secret", origin)
	cfg.Endpoint = fakeEndpoint(origin, auth, connect.ProviderMicrosoft)
	return fakeMicrosoft{connect.NewMicrosoftAdapter(cfg)}
}

func (fakeMicrosoft) Profile(_ context.Context, tok *oauth2.Token) (connect.Profile, error) {
	return connect.Profile{Address: tok.AccessToken, ProviderUID: workUID(tok.AccessToken)}, nil
}

// workUID is an oid.tid uid in the seeded work tenant: the seeded account's
// own for its address, a stable one derived from any other.
func workUID(address string) string {
	if address == "pat@contoso.example" {
		return msWorkUID
	}
	h := hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte(address)); return s[:16] }())
	return fmt.Sprintf("%s-%s-%s-%s-%s.33333333-dddd-eeee-ffff-444444444444", h[:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// verifies reports whether verifier is the S256 preimage of challenge
// (RFC 7636 section 4.6), as a real provider checks.
func verifies(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return verifier != "" && base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}
