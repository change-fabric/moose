// Package connect serves the connect page, /connect: the one hosted page
// moose-email has besides login. It runs one OAuth web flow per provider
// adapter (Google: offline access, gmail.readonly and gmail.compose; Microsoft:
// the /common authority and the mail scopes), always with state and PKCE, at
// /connect/{provider}/start and /connect/{provider}/callback. It stores each
// connected mailbox as an account that is read-only until send is enabled, and
// lists every account with a provider badge and the controls R9 asks for.
//
// Enabling send needs a passkey approval, so the Enable send button creates an
// `account-send-enable` request with the approver and sends the browser there.
// Disabling send, reconnecting and disconnecting apply directly.
//
// Everything is behind a dashboard session; every POST also checks a
// double-submit CSRF token and the request origin.
package connect

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/webui"
	"github.com/change-fabric/moose/internal/workspace/session"
)

// Paths served by Handler. Mount the handler at Prefix.
const (
	Prefix = "/connect/"
	// PagePath is the accounts page for every provider. Mount the handler at
	// PagePath too, since Prefix alone does not match it.
	PagePath = "/connect"
	// LegacyPagePath is the page's Google-era address. A GET there redirects
	// permanently to PagePath, so bookmarks and old links keep working.
	LegacyPagePath = "/connect/google"
	// StartPath and CallbackPath are the Google routes. They are the
	// {provider}=google case of StartPathFor and CallbackPathFor, so the
	// redirect URI already registered with Google is unchanged and needs no
	// redirect.
	StartPath    = "/connect/google/start"
	CallbackPath = "/connect/google/callback"
)

// StartPathFor is the route that starts a connect for a provider.
func StartPathFor(provider string) string { return Prefix + provider + "/start" }

// CallbackPathFor is the OAuth redirect route for a provider.
func CallbackPathFor(provider string) string { return Prefix + provider + "/callback" }

// Google scopes. Send is gated in code, so compose is requested up front.
const (
	ScopeReadonly = "https://www.googleapis.com/auth/gmail.readonly"
	ScopeCompose  = "https://www.googleapis.com/auth/gmail.compose"
)

// SessionCookie names the shared workspace session cookie (moose_ws). The older
// moose_session cookie is never read.
const SessionCookie = session.CookieName

const (
	csrfCookie = "moose_csrf"
	// CSRFHeader carries the double-submit token on the JSON API.
	CSRFHeader = "X-CSRF-Token"
	// LoginPath is the dashboard sign-in, served by the authorization server.
	LoginPath = "/connect/login"
	// SignOutPath ends the dashboard session (POST with the CSRF token);
	// SignedOutPath is the page it lands on.
	SignOutPath   = "/connect/signout"
	SignedOutPath = "/connect/signed-out"
)

// Profile is what moose learns about a freshly authorized mailbox.
type Profile struct {
	Address     string
	DisplayName string
	// ProviderUID is the provider's stable identity for the mailbox (Microsoft:
	// tid.oid). Empty means the lowercased address is the identity (Google).
	ProviderUID string
	Caps        provider.Capabilities
	// NoMail means the provider said this account has no mailbox, so mail access
	// it was once stored with is gone.
	NoMail bool
}

// ProfileFunc looks up the mailbox behind a token source.
type ProfileFunc func(ctx context.Context, ts oauth2.TokenSource) (Profile, error)

// Authenticator resolves the signed-in owner of a request.
type Authenticator interface {
	Owner(r *http.Request) (owner string, ok bool)
}

// SessionAuthenticator is an Authenticator that also reports why a request is
// not signed in and can renew the session cookie on the response. SessionAuth
// implements it.
type SessionAuthenticator interface {
	Authenticate(w http.ResponseWriter, r *http.Request) (owner string, err error)
}

// ApprovalRequest is what the connect page asks the approver to create.
type ApprovalRequest struct {
	IdempotencyKey string
	Kind           string
	// Payload is the canonical JSON the approval signs over.
	Payload []byte
	// Preview is shown on the approval page.
	Preview map[string]string
}

// ApprovalResponse is the approver's answer.
type ApprovalResponse struct {
	RequestID     string
	PayloadSHA256 string
	ApprovalURL   string
	ExpiresAt     time.Time
}

// Approver creates approval requests. The HMAC client for moose-approver
// implements it; the connect page only needs this one call.
type Approver interface {
	CreateRequest(ctx context.Context, req ApprovalRequest) (ApprovalResponse, error)
}

// Deps wires a Server.
type Deps struct {
	Store store.Store
	Seal  envelope.Sealer
	// OAuth is the Google web client; build it with GoogleConfig. Together with
	// Profile it registers the Google adapter; leave both nil to offer other
	// providers only.
	OAuth   *oauth2.Config
	Profile ProfileFunc
	// Adapters are further providers (see NewMicrosoftAdapter). Only providers
	// named here, or Google through OAuth, can be connected or reconnected.
	Adapters []Adapter
	Auth     Authenticator
	// Owner is the single tenant owner. With it an account logo is served to
	// whoever holds its id (see apiLogo); empty keeps logos behind the session.
	Owner string
	// Guard owns sign-out and, with ServiceSecret, the HMAC revocation API the
	// approver calls. The caller wraps the whole app in Guard.Middleware so a
	// pending revocation is retried on every request. Nil in dev setups that
	// use StaticOwner.
	Guard         *session.Guard
	ServiceSecret []byte
	Approver      Approver // nil leaves Enable send unavailable
	// Enables applies an approved Enable sending request (sendflow.Service).
	// The page and the JSON API call it before rendering, for each account
	// with sending off and an open request in the store. Nil skips it.
	Enables EnableApplier
	// SMTPIMAP turns on the SMTP and IMAP provider (email.smtpimap.enabled): its
	// row in the picker and POST /connect/smtpimap/connect. Nil leaves both off.
	SMTPIMAP *SMTPIMAPDeps
	// Proton turns on the Proton Mail row in the picker (email.proton.enabled).
	// False leaves it coming soon.
	Proton bool
	// ProtonConnect is where Bridge is reached (email.proton.*). With Proton on
	// it turns on POST /connect/proton/connect; nil leaves the route a 404.
	ProtonConnect *ProtonDeps
	// CalendarEnabled offers Grant calendar on each account (email.calendar.enabled).
	CalendarEnabled bool
	// CalendarProfile makes the Google sign-in ask for calendar with mail
	// (needs OAuth and CalendarEnabled): the identity lookup for an account that
	// never grants mail. Nil leaves it off.
	CalendarProfile ProfileFunc
	// CalendarCheck reads the calendar once after a sign-in or a calendar grant.
	// Nil skips the check. See CalendarCheck.
	CalendarCheck CalendarCheckFunc
	// RevokeGoogle withdraws a Google account's grant when it is disconnected.
	// Nil only deletes the tokens held here and says that the grant was kept.
	// See GoogleRevoke.
	RevokeGoogle RevokeFunc
	// BaseURL is the public origin, used for origin checks and to confine approval redirects.
	BaseURL string
	// InsecureCookies drops the Secure cookie flag, for http://localhost in dev.
	InsecureCookies bool
	// HTTPClient is used for the token exchange (tests point it at a stub).
	HTTPClient *http.Client
	Now        func() time.Time
	Log        *slog.Logger
	// Bundle is the built React workspace. With it, GET /connect serves
	// the shell and the page is driven by the JSON API; without it (tests, dev)
	// the server-rendered page answers.
	Bundle *webui.Bundle
}

// EnableApplier turns sending on for a once its account-send-enable approval
// verifies, and returns the account as it now stands. It also turns sending
// off.
type EnableApplier interface {
	ApplyEnable(ctx context.Context, a store.Account) (store.Account, bool, error)
	// Disable turns sending off and cancels the account's open enable
	// requests, so none can be applied later.
	Disable(ctx context.Context, a store.Account) error
}

// GoogleConfig builds the OAuth web client for a tenant's Google credentials.
func GoogleConfig(clientID, clientSecret, baseURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Endpoint:     google.Endpoint,
		RedirectURL:  strings.TrimRight(baseURL, "/") + CallbackPath,
		Scopes:       []string{ScopeReadonly, ScopeCompose},
	}
}

// Server is the connect page.
type Server struct {
	d        Deps
	adapters *Registry
	// order is the registered provider names in display order: Google first.
	order   []string
	origin  string
	baseURL *url.URL
	// shell serves the React workspace at PagePath, nil without a Bundle.
	shell http.Handler
}

// AppliesEnables reports whether the page applies approved Enable sending
// requests before it renders.
func (s *Server) AppliesEnables() bool { return s.d.Enables != nil }

// New validates deps and returns the server.
func New(d Deps) (*Server, error) {
	switch {
	case d.Store == nil || d.Seal == nil || d.Auth == nil:
		return nil, errors.New("connect: Store, Seal, OAuth, Profile and Auth are required")
	case (d.OAuth == nil) != (d.Profile == nil):
		return nil, errors.New("connect: Store, Seal, OAuth, Profile and Auth are required")
	case d.Approver != nil && d.Enables == nil:
		// Without it an approved Enable sending never turns sending on.
		return nil, errors.New("connect: Enables is required when Approver is set")
	case d.OAuth == nil && len(d.Adapters) == 0 && d.SMTPIMAP == nil:
		return nil, errors.New("connect: at least one provider is required: OAuth and Profile, or Adapters")
	}
	u, err := url.Parse(d.BaseURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("connect: BaseURL %q is not an origin", d.BaseURL)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	adapters := NewRegistry()
	if d.OAuth != nil {
		adapters.Register(NewGoogleAdapter(d.OAuth, d.Profile))
		if d.CalendarEnabled && d.CalendarProfile != nil {
			adapters.Register(NewGoogleCalendarAdapter(d.OAuth, d.CalendarProfile))
		}
	}
	for _, a := range d.Adapters {
		adapters.Register(a)
	}
	if d.SMTPIMAP != nil {
		adapters.Register(smtpimapAdapter{})
	}
	if d.Proton {
		adapters.Register(protonAdapter{})
		if d.ProtonConnect != nil {
			if err := d.ProtonConnect.Validate(); err != nil {
				return nil, err
			}
		}
	}
	if g, ok := adapters.byName[ProviderGoogle].(*GoogleAdapter); ok && d.CalendarEnabled {
		if ca, ok := adapters.byName[ProviderGoogleCalendar].(*GoogleCalendarAdapter); ok {
			both := *g
			both.calendar = ca
			adapters.Register(&both)
		}
	}
	s := &Server{d: d, adapters: adapters, order: adapters.Names(), baseURL: u, origin: u.Scheme + "://" + u.Host}
	if d.Bundle != nil {
		if s.shell, err = d.Bundle.ShellWithCSP(s.shellCSP()); err != nil {
			return nil, fmt.Errorf("connect: workspace shell: %w", err)
		}
	}
	return s, nil
}

// Handler serves every connect route. Mount it at Prefix.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+PagePath, s.page)
	mux.HandleFunc("GET "+Prefix+"{$}", toPage)
	mux.HandleFunc("GET "+LegacyPagePath, toPage)
	mux.HandleFunc("POST "+SMTPIMAPPath, s.connectSMTPIMAP)
	mux.HandleFunc("POST "+ProtonPath, s.connectProton)
	mux.HandleFunc("POST "+Prefix+"{provider}/start", s.start)
	mux.HandleFunc("GET "+Prefix+"{provider}/callback", s.callback)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/enable-send", s.enableSend)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/disable-send", s.disableSend)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/grant-calendar", s.grantCalendar)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/disconnect", s.disconnect)
	s.apiRoutes(mux)
	mux.HandleFunc("POST "+SignOutPath, s.signOut)
	mux.HandleFunc("GET "+SignedOutPath, s.signedOut)
	if s.d.Guard != nil && len(s.d.ServiceSecret) > 0 {
		mux.Handle(session.ServicePrefix, session.ServiceHandler(s.d.Guard.Revocations, s.d.ServiceSecret, s.d.Now, s.d.Log))
	}
	return secure(mux)
}

// toPage redirects permanently to PagePath, keeping the query (?connected=...).
func toPage(w http.ResponseWriter, r *http.Request) {
	to := PagePath
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusMovedPermanently)
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

// authResult is why a request has no owner.
type authResult int

const (
	authOK authResult = iota
	// authSignedOut: no live session, or the owner is empty.
	authSignedOut
	// authUnreachable: the revocation check could not be answered, so the
	// request is treated as signed out (fail closed).
	authUnreachable
	// authSignOutPending: the browser holds an unfinished sign-out.
	authSignOutPending
)

// authenticate resolves the owner of a request and says why there is none.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (string, authResult) {
	var owner string
	var ok bool
	if sa, is := s.d.Auth.(SessionAuthenticator); is {
		var err error
		owner, err = sa.Authenticate(w, r)
		ok = err == nil
		if errors.Is(err, session.ErrUnreachable) {
			return "", authUnreachable
		}
	} else {
		owner, ok = s.d.Auth.Owner(r)
	}
	if !ok || owner == "" {
		if s.d.Guard != nil && s.d.Guard.PendingSignOut(r) {
			return "", authSignOutPending
		}
		return "", authSignedOut
	}
	return owner, authOK
}

func (s *Server) owner(w http.ResponseWriter, r *http.Request) (string, bool) {
	owner, res := s.authenticate(w, r)
	switch res {
	case authOK:
		return owner, true
	case authUnreachable:
		// Fail closed: a session whose revocation cannot be checked is signed out.
		s.failWith(w, http.StatusUnauthorized, "Your session could not be checked",
			"moose could not confirm you are still signed in, so it signed you out. Sign in again with your passkey. Nothing was changed.", LoginPath, "Sign in")
	case authSignOutPending:
		s.signOutNotFinished(w, r)
	default:
		// A plain page load goes straight to sign-in, which returns here once
		// approved. A form post cannot be replayed, so it explains instead.
		if r.Method == http.MethodGet {
			http.Redirect(w, r, LoginPath, http.StatusSeeOther)
			return "", false
		}
		s.failWith(w, http.StatusUnauthorized, "Your session ended",
			"Sign in again with your passkey, then retry. Nothing was changed.", LoginPath, "Sign in")
	}
	return "", false
}

// ownerPost authenticates a mutating request and checks CSRF and origin.
func (s *Server) ownerPost(w http.ResponseWriter, r *http.Request) (string, bool) {
	owner, ok := s.owner(w, r)
	if !ok {
		return "", false
	}
	if !s.csrfOK(r) {
		s.fail(w, http.StatusForbidden, "Request refused", "The form token was missing or did not match. Reload the page and try again.")
		return "", false
	}
	return owner, true
}

func (s *Server) csrfOK(r *http.Request) bool {
	return s.sameOrigin(r) && s.tokenOK(r, r.PostFormValue("csrf"))
}

// csrfHeaderOK is csrfOK for the JSON API: the token travels in the
// X-CSRF-Token header, never in a body or the URL.
func (s *Server) csrfHeaderOK(r *http.Request) bool {
	return s.sameOrigin(r) && s.tokenOK(r, r.Header.Get(CSRFHeader))
}

func (s *Server) sameOrigin(r *http.Request) bool {
	// Referrer-Policy is same-origin, so a same-origin form post carries a real
	// Origin; "null" (or any other value) is refused.
	if o := r.Header.Get("Origin"); o != "" && o != s.origin {
		s.d.Log.Warn("connect: csrf refused", "reason", "origin", "origin", o)
		return false
	}
	if sf := r.Header.Get("Sec-Fetch-Site"); sf != "" && sf != "same-origin" && sf != "none" {
		return false
	}
	return true
}

func (s *Server) tokenOK(r *http.Request, got string) bool {
	c, err := r.Cookie(csrfCookie)
	if err != nil || c.Value == "" {
		s.d.Log.Warn("connect: csrf refused", "reason", "no cookie")
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(got)) == 1
}

func (s *Server) cookie(name, value string, maxAge int, sameSite http.SameSite) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: Prefix, MaxAge: maxAge, HttpOnly: true,
		Secure: !s.d.InsecureCookies, SameSite: sameSite}
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("connect: random: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ---- start and callback ----

// adapterFor resolves the {provider} segment of a connect route. A provider
// that is not registered (unknown, or switched off in config) is not found.
func (s *Server) adapterFor(w http.ResponseWriter, r *http.Request) (Adapter, bool) {
	ad, err := s.adapters.Get(r.PathValue("provider"))
	if err != nil || s.adapters.isCredential(ad.Name()) {
		// A provider that connects by form has no OAuth start or callback.
		s.fail(w, http.StatusNotFound, "Provider not available", "That account provider is not available on this moose.")
		return nil, false
	}
	return ad, true
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerPost(w, r)
	if !ok {
		return
	}
	ad, ok := s.adapterFor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	accts, err := s.d.Store.ListAccounts(ctx, owner)
	if err != nil {
		s.internal(w, "list accounts", err)
		return
	}
	st := store.ConnectState{Owner: owner}
	if id := r.PostFormValue("account_id"); id != "" {
		a, ok := findByID(accts, id)
		if !ok || a.Owner != owner {
			s.fail(w, http.StatusNotFound, "Account not found", "That account is not connected here.")
			return
		}
		if accountProvider(a) != providerOf(ad) {
			s.fail(w, http.StatusConflict, "Wrong provider", fmt.Sprintf("%s is a %s account. Reconnect it with %s.", a.Address, providerLabel(s.adapters, accountProvider(a)), providerLabel(s.adapters, accountProvider(a))))
			return
		}
		st.ReconnectID = id
		if ad.Name() == ProviderGoogle && !hasMail(a) {
			// A calendar-only account reconnects without asking for mail.
			if ca, err := s.adapters.Get(ProviderGoogleCalendar); err == nil {
				ad = ca
			}
		}
	}
	st.Provider = ad.Name()
	state := randomToken(32)
	verifier := oauth2.GenerateVerifier()
	st.Hash, st.Verifier = store.HashSecret(state), verifier
	st.Expires = s.d.Now().Add(store.ConnectStateTTL)
	if err := s.d.Store.PutConnectState(ctx, st); err != nil {
		s.internal(w, "store connect state", err)
		return
	}
	hint, cfg := "", ad.OAuthConfig(nil)
	if a, ok := findByID(accts, st.ReconnectID); ok {
		hint, cfg = a.Address, ad.ReconnectConfig(a)
	}
	opts := append([]oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}, ad.AuthOptions(hint)...)
	http.Redirect(w, r, cfg.AuthCodeURL(state, opts...), http.StatusSeeOther)
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	ad, ok := s.adapterFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if ad.Name() == ProviderMicrosoft && q.Get("admin_consent") != "" && q.Get("state") == "" {
		// The tenant administrator's browser, not the owner's: a static page with
		// no session and nothing stored.
		s.adminConsentAnswer(w, q)
		return
	}
	owner, ok := s.owner(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	state := q.Get("state")
	if state == "" {
		s.fail(w, http.StatusBadRequest, "Connect link invalid", "The connect request had no state. Start again from the connect page.")
		return
	}
	st, err := s.d.Store.TakeConnectState(ctx, store.HashSecret(state), s.d.Now())
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, http.StatusBadRequest, "Connect link expired", "That connect link expired or was already used. Start again from the connect page.")
		return
	}
	if err != nil {
		s.internal(w, "take connect state", err)
		return
	}
	if st.Owner != owner {
		s.fail(w, http.StatusForbidden, "Wrong session", "This connect attempt was started by a different session.")
		return
	}
	if st.Provider == ProviderGoogleCalendar && ad.Name() == ProviderGoogle {
		// The calendar-only path returns on Google's callback, the one redirect
		// URI Google has on file.
		if ca, err := s.adapters.Get(ProviderGoogleCalendar); err == nil {
			ad = ca
		}
	}
	if stProvider(st) != ad.Name() {
		s.fail(w, http.StatusBadRequest, "Connect link invalid", "This connect attempt was started for a different provider. Start again from the connect page.")
		return
	}
	label := ad.Label()
	if e := q.Get("error"); e != "" {
		ec := ad.CallbackError(e, q.Get("error_description"))
		if st.GrantAccountID != "" && e == "access_denied" {
			ec = ErrorCopy{Title: label + " calendar access was declined",
				Message: "The permissions were declined, so nothing changed. Mail still works exactly as before. Use Grant calendar again to retry."}
		}
		if ec.Href != "" {
			s.failWith(w, http.StatusBadRequest, ec.Title, ec.Message, ec.Href, ec.Label)
			return
		}
		s.fail(w, http.StatusBadRequest, ec.Title, ec.Message)
		return
	}
	code := q.Get("code")
	if code == "" {
		s.fail(w, http.StatusBadRequest, "Connect link invalid", label+" returned no authorization code.")
		return
	}
	if st.GrantAccountID != "" {
		s.grantCallback(w, r, ad, st, owner, code)
		return
	}
	xctx := ctx
	if s.d.HTTPClient != nil {
		xctx = context.WithValue(ctx, oauth2.HTTPClient, s.d.HTTPClient)
	}
	tok, err := ad.OAuthConfig(nil).Exchange(xctx, code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		s.d.Log.Warn("connect: token exchange failed", "provider", ad.Name(), "err", err.Error())
		s.fail(w, http.StatusBadGateway, label+" refused the code", "The authorization code could not be exchanged. Start again.")
		return
	}
	rawScope, _ := tok.Extra("scope").(string)
	granted, noMail := strings.Fields(rawScope), ""
	gmail, _ := ad.(*GoogleAdapter)
	if gmail != nil && gmail.calendar != nil {
		if len(granted) == 0 {
			// Google omits scope only when it equals the request.
			cfg := ad.OAuthConfig(nil)
			if st.ReconnectID != "" {
				a, err := s.d.Store.GetAccount(ctx, owner, st.ReconnectID)
				if err != nil {
					s.internal(w, "get account", err)
					return
				}
				cfg = ad.ReconnectConfig(a)
			}
			granted = cfg.Scopes
		}
		if len(scopes.Of(ProviderGoogle, store.ServiceMail, granted)) == 0 {
			if ca := gmail.calendarFor(granted); ca != nil {
				ad, noMail = ca, noMailDeclined
			}
		}
	}
	if missing := ad.MissingScopes(granted, nil); len(missing) > 0 {
		if asksCalendar(ad) {
			s.fail(w, http.StatusBadRequest, "Permissions missing",
				"Allow both mail permissions to connect mail, or both calendar permissions to connect only a calendar. Missing: "+strings.Join(missing, ", ")+". Nothing was saved.")
			return
		}
		s.fail(w, http.StatusBadRequest, "Permissions missing",
			"moose needs every permission it asked for on the "+label+" screen. Missing: "+strings.Join(missing, ", ")+". Nothing was saved.")
		return
	}
	if tok.RefreshToken == "" {
		s.fail(w, http.StatusBadGateway, "No refresh token", label+" did not return a refresh token. Remove moose from your "+label+" account's third-party access and connect again.")
		return
	}
	prof, err := ad.Profile(xctx, tok)
	if errors.Is(err, provider.ErrNoMailbox) && gmail != nil {
		ca := gmail.calendarFor(granted)
		if ca == nil {
			s.fail(w, http.StatusBadRequest, "This account has no Gmail", "Google says this account has no Gmail. Nothing was changed."+noGmailAdvice(gmail, st))
			return
		}
		ad, noMail = ca, noMailNoGmail
		prof, err = ad.Profile(xctx, tok)
		prof.NoMail = true
	}
	if err != nil || prof.Address == "" {
		s.d.Log.Warn("connect: profile lookup failed", "provider", ad.Name(), "err", fmt.Sprint(err))
		s.fail(w, http.StatusBadGateway, "Could not read the mailbox", label+" accepted the code but the mailbox profile could not be read. Start again.")
		return
	}
	askedCal, hadCal, err := s.calendarBefore(ctx, owner, ad, st, prof)
	if err != nil {
		s.internal(w, "list accounts", err)
		return
	}
	all, mail := ad.Grant(granted)
	acct, err := s.saveAccount(ctx, owner, ad, st, prof, tok.RefreshToken, all, mail)
	switch {
	case errors.Is(err, errWrongAccount):
		s.fail(w, http.StatusConflict, "Different "+label+" account", err.Error())
		return
	case errors.Is(err, errCalendarOnlyOverMail):
		s.fail(w, http.StatusConflict, "Mail is already connected", err.Error())
		return
	case err != nil:
		s.internal(w, "save account", err)
		return
	}
	key := "connected"
	if st.ReconnectID != "" {
		key = "reconnected"
	}
	dest := PagePath + "?" + key + "=" + url.QueryEscape(acct.ID)
	if noMail != "" {
		dest += "&nomail=" + noMail
	}
	if _, has := acct.Services[store.ServiceCalendar]; askedCal && !has {
		reason := noCalendarGiven
		if hadCal {
			reason = noCalendarLost
		}
		dest += "&nocal=" + reason
	}
	if !isCalendarOnly(ad) { // that sign-in read the calendar to identify the account
		dest = s.checkCalendar(ctx, owner, acct.ID, tok, dest)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

var errWrongAccount = errors.New("wrong account")

// errCalendarOnlyOverMail: a calendar-only sign-in carries no mail scopes, and
// the account shares one refresh token, so saving it would strip Gmail access.
var errCalendarOnlyOverMail = errors.New("calendar-only sign-in would replace mail access")

// stProvider is the provider a connect state was started for; a state from
// before the field existed is Google's.
func stProvider(st store.ConnectState) string {
	if st.Provider == "" {
		return ProviderGoogle
	}
	return st.Provider
}

// accountProvider is an account's provider; the zero value is Google.
func accountProvider(a store.Account) string {
	if a.Provider == "" {
		return ProviderGoogle
	}
	return a.Provider
}

// providerLabel is a provider's display name, or its raw name when no adapter
// is registered for it (a provider switched off in config).
func providerLabel(r *Registry, name string) string {
	if ad, err := r.Get(name); err == nil {
		return ad.Label()
	}
	switch name {
	case ProviderMicrosoft:
		return "Microsoft"
	case ProviderSMTPIMAP:
		return smtpimapAdapter{}.Label()
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// adminConsentAnswer is what the administrator sees after approving (or not)
// on the Microsoft consent screen.
func (s *Server) adminConsentAnswer(w http.ResponseWriter, q url.Values) {
	if strings.EqualFold(q.Get("admin_consent"), "true") {
		s.failWith(w, http.StatusOK, "moose is approved", "Your organization's administrator approved moose. The person connecting a mailbox can now connect it again from the moose accounts page.", PagePath, "Go to moose accounts")
		return
	}
	s.failWith(w, http.StatusOK, "moose was not approved", "The administrator consent was not granted, so people in this organization still cannot connect. Nothing was changed.", PagePath, "Go to moose accounts")
}

// writeCredential stores a freshly sealed credential, re-reading the version
// and trying once more if another writer (a token refresh) got there first.
func (s *Server) writeCredential(ctx context.Context, owner, id string, sealed []byte) error {
	for attempt := 0; ; attempt++ {
		cur, err := s.d.Store.GetAccount(ctx, owner, id)
		if err != nil {
			return err
		}
		err = s.d.Store.SetAccountCredential(ctx, owner, id, sealed, cur.Version)
		if errors.Is(err, store.ErrConflict) && attempt == 0 {
			continue
		}
		return err
	}
}

// mergeMailGrant records the mail grant while keeping any other service.
func mergeMailGrant(have map[string]store.ServiceGrant, scopes []string, now time.Time) map[string]store.ServiceGrant {
	out := make(map[string]store.ServiceGrant, len(have)+1)
	for k, v := range have {
		out[k] = v
	}
	out[store.ServiceMail] = store.ServiceGrant{Scopes: scopes, GrantedAt: now}
	return out
}

// keepCoveredCalendar narrows a Microsoft calendar grant to the scopes the new
// token holds, and removes it when there are none. A refresh names every
// recorded scope, and Microsoft refuses all of them if the token lacks one.
func keepCoveredCalendar(services map[string]store.ServiceGrant, granted []string, now time.Time) {
	cal, ok := services[store.ServiceCalendar]
	if !ok {
		return
	}
	if cal.Scopes = scopes.Of(ProviderMicrosoft, store.ServiceCalendar, granted); len(cal.Scopes) == 0 {
		delete(services, store.ServiceCalendar)
		return
	}
	cal.GrantedAt, cal.LastError = now, "" // the new token covers it: a new grant
	services[store.ServiceCalendar] = cal
}

// unionServiceScopes keeps the account's scope list covering every service it
// still holds, so a mail reconnect does not overwrite it with the mail pair.
func unionServiceScopes(base []string, services map[string]store.ServiceGrant) []string {
	out := base
	for _, g := range services {
		out = scopes.Union(out, g.Scopes)
	}
	return out
}

// saveAccount creates the account or reattaches the same Google identity to its
// existing one, so a reconnect keeps the id, colour and nickname.
func (s *Server) saveAccount(ctx context.Context, owner string, ad Adapter, st store.ConnectState, p Profile, refresh string, allScopes, mailScopes []string) (store.Account, error) {
	name := providerOf(ad)
	calOnly := isCalendarOnly(ad)
	uid := p.ProviderUID
	if uid == "" {
		uid = strings.ToLower(strings.TrimSpace(p.Address))
	}
	accts, err := s.d.Store.ListAccounts(ctx, owner)
	if err != nil {
		return store.Account{}, err
	}
	var existing *store.Account
	for i := range accts {
		if accts[i].ProviderUID == uid && accountProvider(accts[i]) == name {
			existing = &accts[i]
		}
	}
	if existing == nil && p.ProviderUID == "" {
		// Only an identity that is the address itself can be matched by address.
		if a, err := s.d.Store.FindAccountByAddress(ctx, owner, p.Address); err == nil && accountProvider(a) == name {
			existing = &a
		}
	}
	if st.ReconnectID != "" {
		target, ok := findByID(accts, st.ReconnectID)
		if !ok {
			return store.Account{}, fmt.Errorf("account %s is no longer connected", st.ReconnectID)
		}
		if existing == nil || existing.ID != target.ID {
			return store.Account{}, fmt.Errorf("%w: you signed in to %s as %s, but %s (%s) belongs to a different mailbox. Nothing was changed.",
				errWrongAccount, ad.Label(), p.Address, target.Nickname, target.Address)
		}
	}
	// A disconnected account, or one whose Gmail is gone, has no mail access left
	// to lose, only the record of what it once granted.
	gone := existing != nil && (existing.Status == store.StatusDisconnected || p.NoMail)
	if calOnly && existing != nil && hasMail(*existing) && !gone {
		return store.Account{}, fmt.Errorf("%w: %s already has mail connected, and mail was not allowed this time. Saving that would drop its Gmail access, so nothing was changed. Sign in with Google again and allow both mail permissions.",
			errCalendarOnlyOverMail, existing.Address)
	}
	now := s.d.Now().UTC()
	if existing != nil {
		sealed, err := s.d.Seal.Seal(ctx, []byte(refresh), envelope.Context{Owner: owner, AccountID: existing.ID})
		if err != nil {
			return store.Account{}, err
		}
		// The credential goes first, then the profile and status, so a crash
		// between the two leaves the account needing reauth rather than "ok"
		// with a stale credential.
		if err := s.writeCredential(ctx, owner, existing.ID, sealed); err != nil {
			return store.Account{}, err
		}
		var patch store.AccountPatch
		if calOnly {
			// Only the calendar grant changes; mail, if the account has it, stays
			// exactly as it was, and so do its address and capabilities.
			have, held := existing.Services, existing.Scopes
			if gone {
				have, held = nil, nil
			}
			services := mergeServiceGrant(have, store.ServiceCalendar, allScopes, now)
			patch = store.AccountPatch{
				Status: store.Ptr(store.StatusOK), LastError: store.Ptr(""),
				Scopes: store.Ptr(unionServiceScopes(held, services)), Services: store.Ptr(services),
			}
			if gone {
				patch.SendEnabled = store.Ptr(false)
			}
		} else {
			services := mergeMailGrant(existing.Services, mailScopes, now)
			if name == ProviderMicrosoft {
				keepCoveredCalendar(services, allScopes, now)
			}
			if asksCalendar(ad) {
				setCalendar(services, allScopes, now)
			}
			patch = store.AccountPatch{
				Status: store.Ptr(store.StatusOK), LastError: store.Ptr(""),
				Address: store.Ptr(p.Address), ProviderUID: store.Ptr(uid), Caps: store.Ptr(p.Caps), Scopes: store.Ptr(unionServiceScopes(allScopes, services)),
				Services: store.Ptr(services),
			}
		}
		if p.DisplayName != "" {
			patch.DisplayName = store.Ptr(p.DisplayName)
		}
		if err := s.d.Store.UpdateAccount(ctx, owner, existing.ID, patch); err != nil {
			return store.Account{}, err
		}
		return s.d.Store.GetAccount(ctx, owner, existing.ID)
	}
	used := make([]string, len(accts))
	for i, o := range accts {
		used[i] = palette.UsedColor(o.Color, o.ColorIndex)
	}
	color, pattern := palette.Assign(used)
	a := store.Account{
		Owner: owner, ID: store.NewAccountID(), Provider: name, ProviderUID: uid, Address: p.Address,
		DisplayName: p.DisplayName, ColorIndex: len(accts), Color: color, Pattern: pattern, Status: store.StatusOK,
		SendEnabled: false, HourlyCap: store.DefaultHourlyCap, Caps: p.Caps, Scopes: allScopes,
		Services:  newServices(calOnly, allScopes, mailScopes, now),
		IsDefault: len(accts) == 0, Created: now, Updated: now,
	}
	if asksCalendar(ad) {
		setCalendar(a.Services, allScopes, now)
	}
	if a.RefreshToken, err = s.d.Seal.Seal(ctx, []byte(refresh), envelope.Context{Owner: owner, AccountID: a.ID}); err != nil {
		return store.Account{}, err
	}
	base := st.Nickname
	if base == "" {
		base = defaultNickname(p.Address)
	}
	for i := 1; i <= 50; i++ {
		a.Nickname = nicknameTry(base, name, i, st.Nickname != "" || !sharesAddress(accts, p.Address))
		err = s.d.Store.CreateAccount(ctx, a)
		if !errors.Is(err, store.ErrNicknameTaken) || st.Nickname != "" {
			return a, err
		}
	}
	return store.Account{}, store.ErrNicknameTaken
}

// newServices is a new account's grants: calendar alone for a calendar-only
// connect, the mail grant otherwise.
func newServices(calOnly bool, allScopes, mailScopes []string, now time.Time) map[string]store.ServiceGrant {
	if calOnly {
		return mergeServiceGrant(nil, store.ServiceCalendar, allScopes, now)
	}
	return mergeMailGrant(nil, mailScopes, now)
}

// defaultNickname derives a nickname from the local part of an address.
func defaultNickname(address string) string {
	local, _, _ := strings.Cut(address, "@")
	var b strings.Builder
	for _, r := range strings.ToLower(local) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 24 {
		out = out[:24]
	}
	if out == "" {
		return "account"
	}
	return out
}

// sharesAddress reports whether another account already holds address.
func sharesAddress(accts []store.Account, address string) bool {
	for _, a := range accts {
		if strings.EqualFold(a.Address, address) {
			return true
		}
	}
	return false
}

// nicknameTry is the i-th nickname to try for a new account. The first is base.
// An address that already backs another account (Proton mail plus a Google
// calendar, say) next tries base-provider, such as pat-google, and only then
// a numeric suffix. numbered is true for a nickname the owner chose or an
// address no other account holds: those only ever get the numeric suffix.
func nicknameTry(base, providerName string, i int, numbered bool) string {
	if numbered || i == 1 {
		return suffixed(base, i)
	}
	label := map[string]string{store.ProviderSMTPIMAP: "imap"}[providerName]
	if label == "" {
		label = providerName
	}
	withProvider := base + "-" + label
	if len(withProvider) > 24 {
		withProvider = base[:max(0, 24-len(label)-1)] + "-" + label
	}
	return suffixed(withProvider, i-1)
}

// suffixed returns base for i == 1 and base-i otherwise, within 24 characters.
func suffixed(base string, i int) string {
	if i == 1 {
		return base
	}
	suf := fmt.Sprintf("-%d", i)
	if len(base)+len(suf) > 24 {
		base = base[:24-len(suf)]
	}
	return base + suf
}

func findByID(accts []store.Account, id string) (store.Account, bool) {
	for _, a := range accts {
		if a.ID == id {
			return a, true
		}
	}
	return store.Account{}, false
}

// ---- account actions ----

func (s *Server) account(w http.ResponseWriter, r *http.Request, owner string) (store.Account, bool) {
	a, oe := s.lookupAccount(r.Context(), owner, r.PathValue("id"))
	if oe != nil {
		s.opFail(w, oe)
		return store.Account{}, false
	}
	return a, true
}

// opFail renders a refused action as the error page, logging its cause.
func (s *Server) opFail(w http.ResponseWriter, oe *opErr) {
	if oe.cause != "" {
		s.d.Log.Error("connect: "+oe.cause, "code", oe.code)
	}
	s.fail(w, oe.status, oe.title, oe.msg)
}

func (s *Server) disableSend(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerPost(w, r)
	if !ok {
		return
	}
	a, ok := s.account(w, r, owner)
	if !ok {
		return
	}
	if oe := s.disableSendOp(r.Context(), owner, a); oe != nil {
		s.opFail(w, oe)
		return
	}
	http.Redirect(w, r, PagePath+"?sendoff="+url.QueryEscape(a.ID), http.StatusSeeOther)
}

func (s *Server) disconnect(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerPost(w, r)
	if !ok {
		return
	}
	a, ok := s.account(w, r, owner)
	if !ok {
		return
	}
	kept, oe := s.disconnectOp(r.Context(), owner, a, r.PostFormValue("confirm"))
	if oe != nil {
		s.opFail(w, oe)
		return
	}
	dest := PagePath + "?disconnected=" + url.QueryEscape(a.ID)
	if kept {
		dest += "&access=" + googleKept
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// signOut revokes the workspace session, expires its cookies and lands on a
// page that holds no account data. It needs the CSRF token like every other
// form, so another site cannot sign the owner out. It succeeds only once the
// revocation row is written; otherwise it says sign-out did not finish and
// offers Retry, and the next request retries the write.
func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	if !s.csrfOK(r) {
		s.fail(w, http.StatusForbidden, "Request refused", "The form token was missing or did not match. Reload the page and try again.")
		return
	}
	if s.d.Guard == nil {
		s.fail(w, http.StatusServiceUnavailable, "Sign out unavailable", "This moose has no workspace session configured.")
		return
	}
	if err := s.d.Guard.SignOut(w, r); err != nil {
		s.signOutNotFinished(w, r)
		return
	}
	w.Header().Set("Clear-Site-Data", `"cache"`)
	http.Redirect(w, r, SignedOutPath, http.StatusSeeOther)
}

// signOutNotFinished says the sign-out did not complete and offers Retry, a
// POST to the same route with the CSRF token. The session is already treated
// as signed out on this browser.
func (s *Server) signOutNotFinished(w http.ResponseWriter, r *http.Request) {
	csrf := randomToken(24)
	if c, err := r.Cookie(csrfCookie); err == nil && c.Value != "" {
		csrf = c.Value
	}
	s.setCSRF(w, csrf)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = notFinishedTmpl.Execute(w, map[string]any{"CSRF": csrf, "Action": SignOutPath})
}

func (s *Server) signedOut(w http.ResponseWriter, _ *http.Request) {
	s.failWith(w, http.StatusOK, "Signed out", "You are signed out of moose. Sign in again with your passkey to manage your accounts.", LoginPath, "Sign in")
}

func (s *Server) enableSend(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerPost(w, r)
	if !ok {
		return
	}
	a, ok := s.account(w, r, owner)
	if !ok {
		return
	}
	dest, oe := s.enableSendOp(r.Context(), a)
	if oe != nil {
		s.opFail(w, oe)
		return
	}
	if dest == "" {
		http.Redirect(w, r, PagePath, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}
