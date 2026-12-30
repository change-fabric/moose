package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/accountprov"
	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/envelope"
	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/pages"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/approver/webauthn"
	"github.com/change-fabric/moose/internal/approver/webauthn/webauthntest"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/smtpimap"
	"github.com/change-fabric/moose/internal/email/smtpimap/smtpimaptest"
	"github.com/change-fabric/moose/internal/oauthas"
	"github.com/change-fabric/moose/internal/webui"
	"github.com/change-fabric/moose/internal/workspace/session"
)

const owner = "pat"

// Options pick what a stack is seeded with.
type Options struct {
	// Providers is "google" (a Google-only deployment), "google,microsoft"
	// (email.microsoft.enabled), "google,smtpimap" (email.smtpimap.enabled,
	// with in-process SMTP and IMAP servers) or "google,proton"
	// (email.proton.enabled, in front of an in-process fake Bridge), all with
	// fake adapters.
	Providers string `json:"providers"`
	// Corpus is "small", "large" (600 history items) or "empty".
	Corpus string `json:"corpus"`
	// Enrolled registers the software passkey. False leaves the stack with no
	// passkey and an enrollment link in Info, for a browser's own authenticator.
	Enrolled bool `json:"enrolled"`
}

// Info describes a seeded stack to the tests.
type Info struct {
	Options
	Origin    string            `json:"origin"`
	Commit    string            `json:"commit"`
	Enroll    string            `json:"enroll_url,omitempty"`
	Pending   map[string]string `json:"pending"`
	History   int               `json:"history"`
	Accounts  map[string]string `json:"accounts"`
	ServerNow time.Time         `json:"server_now"`
	// SMTPIMAP is the in-process mail server a "google,smtpimap" stack runs,
	// for the connect form's host and port fields. Nil on other stacks.
	SMTPIMAP *SMTPIMAPInfo `json:"smtpimap,omitempty"`
	// Proton is the fake Bridge a "google,proton" stack runs. Nil on other stacks.
	Proton *ProtonInfo `json:"proton,omitempty"`
}

// ProtonInfo says who may log in to the fake Bridge and the fingerprint of the
// self-signed certificate it presents. The form never carries its host or ports.
type ProtonInfo struct {
	Fingerprint string            `json:"fingerprint"`
	Users       map[string]string `json:"users"` // Bridge username to Bridge password
}

// SMTPIMAPInfo says where the in-process mail server listens and who may log in.
type SMTPIMAPInfo struct {
	Host     string            `json:"host"`
	SMTPPort int               `json:"smtp_port"`
	IMAPPort int               `json:"imap_port"`
	Users    map[string]string `json:"users"` // address to password
}

// clock is real time plus an offset the tests move.
type clock struct{ off atomic.Int64 }

func (c *clock) Now() time.Time { return time.Now().Add(time.Duration(c.off.Load())) }

// stack is one seeded moose-email plus moose-approver on one origin.
type stack struct {
	opts   Options
	origin string
	dir    string
	clk    *clock

	emailSt estore.Store
	// calCheck is how the calendar answers the read after a sign-in: "" works,
	// "refused" or "unavailable".
	calCheck atomic.Value
	apprSt   *store.Store
	secret   []byte
	guard    *session.Guard
	auth     *webauthntest.Authenticator
	client   *api.Client
	send     *sendflow.Service
	provs    *fakeProviders
	seal     envelope.Sealer
	mail     *smtpimaptest.Server
	bridge   *smtpimaptest.Server
	handler  http.Handler
	closers  []func()

	mu      sync.Mutex
	pending map[string]string
	history int
	enroll  string
}

func (s *stack) Close() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	_ = os.RemoveAll(s.dir)
}

type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// approverBridge is the connect page's view of the approver, in process.
type approverBridge struct{ sendflow.ConnectApprover }

func newStack(opts Options, origin string, auth authOrigins) (*stack, error) {
	if opts.Providers == "" {
		opts.Providers = "google"
	}
	if opts.Corpus == "" {
		opts.Corpus = "small"
	}
	if opts.Providers != "google" && opts.Providers != "google,microsoft" && opts.Providers != "google,smtpimap" && opts.Providers != "google,proton" {
		return nil, fmt.Errorf("providers %q: want google, google,microsoft, google,smtpimap or google,proton", opts.Providers)
	}
	dir, err := os.MkdirTemp("", "moose-webfixture-")
	if err != nil {
		return nil, err
	}
	s := &stack{opts: opts, origin: origin, dir: dir, clk: &clock{}, pending: map[string]string{}}
	fail := func(err error) (*stack, error) { s.Close(); return nil, err }

	eb, err := sqlite.Open(context.Background(), filepath.Join(dir, "email.db"))
	if err != nil {
		return fail(err)
	}
	s.closers = append(s.closers, func() { _ = eb.Close() })
	ab, err := sqlite.Open(context.Background(), filepath.Join(dir, "approver.db"))
	if err != nil {
		return fail(err)
	}
	s.closers = append(s.closers, func() { _ = ab.Close() })

	key := make([]byte, 32)
	_, _ = rand.Read(key)
	seal, err := envelope.NewLocal(key)
	if err != nil {
		return fail(err)
	}
	s.seal = seal
	s.emailSt = estore.NewWithClock(eb, s.clk.Now)
	s.apprSt = store.NewWithClock(ab, seal, s.clk.Now)
	signer, err := receipt.GenerateLocalSigner()
	if err != nil {
		return fail(err)
	}
	pub, _ := signer.PublicKeyPEM()
	s.secret = []byte(strings.Repeat("fixture-secret-", 4))

	u := origin[strings.Index(origin, "://")+3:]
	rpID := strings.Split(u, ":")[0]
	wa, err := webauthn.New(webauthn.Config{RPID: rpID, Origin: origin}, s.apprSt, s.clk.Now)
	if err != nil {
		return fail(err)
	}
	mgr, err := session.NewManager(s.secret)
	if err != nil {
		return fail(err)
	}
	mgr.Now = s.clk.Now
	s.guard = &session.Guard{Manager: mgr, Revocations: session.StoreRevocations{Store: s.emailSt}, Insecure: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.auth = webauthntest.New(rpID, origin)

	bundle, err := webui.Embedded()
	if err != nil {
		return fail(err)
	}

	apiSrv := (&api.Server{Store: s.apprSt, Owner: owner, BaseURL: origin, Secret: s.secret, Now: s.clk.Now}).Handler()
	s.client = &api.Client{BaseURL: origin, Secret: s.secret, Now: s.clk.Now, HTTP: &http.Client{Transport: handlerTransport{apiSrv}}}

	s.provs = &fakeProviders{log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	smtp := opts.Providers == "google,smtpimap"
	if smtp {
		if s.mail, err = smtpimaptest.New(smtpUsers); err != nil {
			return fail(err)
		}
		s.closers = append(s.closers, s.mail.Close)
		// The only mail servers an smtpimap account can reach are the
		// in-process ones: the dialer refuses anything but loopback.
		s.provs.smtp = &accountprov.Source{Store: s.emailSt, Seal: seal, SMTPIMAPRootCAs: s.mail.Roots, SMTPIMAPDialer: smtpimaptest.Dial}
	}
	if opts.Providers == "google,proton" {
		// A self-signed STARTTLS server stands in for the Mac Mini gateway: it
		// is reachable only with the pin, and the dialer refuses non-loopback.
		if s.bridge, err = smtpimaptest.NewWithOptions(map[string]string{aliceAddress: "bridge-fixture-password"}, smtpimaptest.Options{IMAPStartTLS: true, SelfSigned: true}); err != nil {
			return fail(err)
		}
		s.closers = append(s.closers, s.bridge.Close)
	}
	s.send = &sendflow.Service{Store: s.emailSt, Seal: seal, Approver: s.client, Providers: s.provs,
		ReceiptKey: pub, RPID: rpID, Live: true, Now: s.clk.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	adapters := []connect.Adapter{fakeGoogle(origin, auth), fakeGoogleCalendar(origin, auth)}
	if opts.Providers == "google,microsoft" {
		adapters = append(adapters, newFakeMicrosoft(origin, auth))
	}
	deps := connect.Deps{
		Store: s.emailSt, Seal: seal, Adapters: adapters, BaseURL: origin, InsecureCookies: true,
		Approver: approverBridge{sendflow.ConnectApprover{Approver: s.client}}, Auth: connect.SessionAuth{Guard: s.guard}, Owner: owner,
		Guard: s.guard, ServiceSecret: s.secret, CalendarEnabled: true, Now: s.clk.Now, Bundle: bundle, Enables: s.send,
		CalendarCheck: func(context.Context, estore.Account, oauth2.TokenSource) error {
			switch s.calCheck.Load() {
			case "refused":
				return provider.ErrAuth
			case "unavailable":
				return errors.New("google calendar: 503")
			}
			return nil
		},
	}
	if smtp {
		deps.SMTPIMAP = &connect.SMTPIMAPDeps{
			AllowedHost: func(h string) bool { return h == smtpimaptest.Host },
			RootCAs:     s.mail.Roots, Dialer: smtpimaptest.Dial,
		}
	}
	if s.bridge != nil {
		deps.Proton = true
		deps.ProtonConnect = &connect.ProtonDeps{
			IMAPHost: smtpimaptest.Host, IMAPPort: s.bridge.IMAPPort, IMAPSecurity: smtpimap.SecuritySTARTTLS,
			SMTPHost: smtpimaptest.Host, SMTPPort: s.bridge.SMTPPort, SMTPSecurity: smtpimap.SecuritySTARTTLS,
			Dialer: smtpimaptest.Dial,
		}
	}
	cs, err := connect.New(deps)
	if err != nil {
		return fail(err)
	}
	oa, err := oauthas.New(oauthas.Deps{
		Store: s.emailSt, Seal: seal, Approver: s.client, ReceiptKey: pub, RPID: rpID, Owner: owner,
		BaseURL: origin, InsecureCookies: true, Guard: s.guard, Now: s.clk.Now,
	})
	if err != nil {
		return fail(err)
	}

	mux := http.NewServeMux()
	mux.Handle("GET /assets/{name}", bundle.Assets())
	mux.Handle(api.Prefix, apiSrv)
	h := cs.Handler()
	mux.Handle(connect.Prefix, h)
	mux.Handle(connect.PagePath, h)
	oah := oa.Handler()
	for _, p := range []string{oauthas.LoginPollPath, oauthas.LoginContinuePath} {
		mux.Handle("GET "+p, oah)
	}
	mux.Handle(oauthas.LoginPath, oah) // GET renders the page, POST starts the sign-in
	mux.Handle("/approve/", (&pages.Server{
		Store: s.apprSt, WebAuthn: wa, Signer: signer, RPID: rpID, Origin: origin, Owner: owner,
		Guard: s.guard, Bundle: bundle, InsecureCookies: true, Now: s.clk.Now,
	}).Handler())
	s.handler = s.guard.Middleware(mux)

	if err := s.seed(); err != nil {
		return fail(err)
	}
	return s, nil
}

// ---- in process requests ----

type reply struct {
	Code int
	Body []byte
	Hdr  http.Header
}

func (s *stack) do(method, path string, body any, cookies ...*http.Cookie) reply {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r := httptest.NewRequest(method, s.origin+path, rd)
	if method == http.MethodPost {
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, r)
	return reply{rec.Code, rec.Body.Bytes(), rec.Header()}
}

func (s *stack) enrollPasskey() error {
	tok := store.NewToken()
	if err := s.apprSt.CreateEnrollToken(context.Background(), store.EnrollToken{Hash: store.Hash(tok), Owner: owner, Expires: s.clk.Now().Add(store.EnrollTTL)}); err != nil {
		return err
	}
	begin := s.do(http.MethodPost, "/approve/register/"+tok+"/begin", nil)
	if begin.Code != http.StatusOK {
		return fmt.Errorf("register begin: %d %s", begin.Code, begin.Body)
	}
	var creation protocol.CredentialCreation
	if err := json.Unmarshal(begin.Body, &creation); err != nil {
		return err
	}
	fin := s.do(http.MethodPost, "/approve/register/"+tok+"/finish", json.RawMessage(s.auth.Register(&creation)))
	if fin.Code != http.StatusOK {
		return fmt.Errorf("register finish: %d %s", fin.Code, fin.Body)
	}
	return nil
}

// decide runs a request's passkey ceremony in process with the software passkey.
func (s *stack) decide(id, sha, action, confirmFrom string) error {
	body := map[string]any{"action": action, "drop": []string{}, "items": []map[string]string{{"id": id, "payload_sha256": sha}}}
	if action == "approve" && confirmFrom != "" {
		body["confirm_from"] = []string{confirmFrom}
	}
	begin := s.do(http.MethodPost, "/approve/r/"+id+"/begin", body)
	if begin.Code != http.StatusOK {
		return fmt.Errorf("begin %s: %d %s", id, begin.Code, begin.Body)
	}
	var ca protocol.CredentialAssertion
	if err := json.Unmarshal(begin.Body, &ca); err != nil {
		return err
	}
	fin := s.do(http.MethodPost, "/approve/r/"+id+"/finish", json.RawMessage(s.auth.Assert(&ca)))
	if fin.Code != http.StatusOK {
		return fmt.Errorf("finish %s: %d %s", id, fin.Code, fin.Body)
	}
	return nil
}

// assert answers a browser's WebAuthn request options with the software passkey,
// in the shape the page's script decodes.
func (s *stack) assert(options json.RawMessage) ([]byte, error) {
	var o struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(options, &o); err != nil || o.PublicKey.Challenge == "" {
		return nil, fmt.Errorf("no challenge in the options")
	}
	ch, err := base64.RawURLEncoding.DecodeString(o.PublicKey.Challenge)
	if err != nil {
		return nil, err
	}
	return s.auth.AssertChallenge(ch), nil
}

func (s *stack) info(commit string) Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := map[string]string{}
	for k, v := range s.pending {
		p[k] = v
	}
	accts := map[string]string{}
	for _, a := range fixtureAccounts(s.opts.Providers == "google,microsoft") {
		accts[a.ID] = a.Address
	}
	inf := Info{Options: s.opts, Origin: s.origin, Commit: commit, Enroll: s.enroll, Pending: p, History: s.history, Accounts: accts, ServerNow: s.clk.Now()}
	if s.mail != nil {
		accts["acct-smtpimap"] = aliceAddress
		inf.SMTPIMAP = &SMTPIMAPInfo{Host: smtpimaptest.Host, SMTPPort: s.mail.SMTPPort, IMAPPort: s.mail.IMAPPort, Users: smtpUsers}
	}
	if s.bridge != nil {
		inf.Proton = &ProtonInfo{Fingerprint: s.bridge.Fingerprint, Users: map[string]string{aliceAddress: "bridge-fixture-password"}}
	}
	return inf
}

func outcomeBody(state string, seq int64) api.OutcomeBody {
	if seq == 0 {
		seq = 1
	}
	return api.OutcomeBody{State: state, Seq: seq}
}
