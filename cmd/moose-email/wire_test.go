package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/oauthwire"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/config"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// noRedirect reports a redirect instead of following it.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func noAWS(context.Context) (aws.Config, error) {
	return aws.Config{}, errors.New("aws must not be loaded")
}

func devConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Store.SQLitePath = filepath.Join(t.TempDir(), "email.db")
	cfg.Email = &config.Email{
		Provider: config.ProviderGmail, BaseURL: "http://localhost:8080",
		DevKey:         base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))),
		GoogleClientID: "id", GoogleClientSecret: "secret",
	}
	return cfg
}

func TestConnectIsOffWithoutBaseURL(t *testing.T) {
	cfg := devConfig(t)
	cfg.Email.BaseURL = ""
	w, err := buildConnect(context.Background(), cfg, quiet, noAWS)
	if err != nil || w != nil {
		t.Fatalf("buildConnect = %v, %v; want nil, nil", w, err)
	}
	if w, err := buildConnect(context.Background(), config.Default(), quiet, noAWS); err != nil || w != nil {
		t.Fatalf("no email section: %v, %v", w, err)
	}
}

func TestLocalConnectServesBehindASession(t *testing.T) {
	cfg := devConfig(t)
	w, err := buildConnect(context.Background(), cfg, quiet, noAWS) // sqlite + dev key + env creds: no AWS
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	srv := httptest.NewServer(newHandler("t", mount{connect.Prefix, w.connect.Handler()}))
	defer srv.Close()

	res, err := noRedirect.Get(srv.URL + connect.PagePath)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != connect.LoginPath {
		t.Fatalf("connect page without a session = %d %q, want a redirect to sign-in", res.StatusCode, res.Header.Get("Location"))
	}
	res, err = http.Get(srv.URL + "/healthz")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("healthz = %v, %v", res, err)
	}
	res.Body.Close()
}

func TestDevIdentitySignsTheConnectPageIn(t *testing.T) {
	cfg := devConfig(t)
	cfg.DevIdentity = "pat"
	w, err := buildConnect(context.Background(), cfg, quiet, noAWS)
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	srv := httptest.NewServer(w.connect.Handler())
	defer srv.Close()
	res, err := http.Get(srv.URL + connect.PagePath)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(body), `<div id="root">`) {
		t.Fatalf("page = %d %q, want the workspace shell", res.StatusCode, body)
	}
	if list := apiList(t, w); !strings.Contains(list.SendNote, "read-only for now") {
		t.Fatalf("accounts api send note = %q", list.SendNote)
	}

	// The dev identity is honoured only in dev.
	cfg.Env = config.EnvProd
	w2, err := buildConnect(context.Background(), cfg, quiet, noAWS)
	if err != nil {
		t.Fatal(err)
	}
	defer w2.store.Close()
	srv2 := httptest.NewServer(w2.connect.Handler())
	defer srv2.Close()
	res2, _ := noRedirect.Get(srv2.URL + connect.PagePath)
	res2.Body.Close()
	if res2.StatusCode != http.StatusSeeOther {
		t.Fatalf("prod page with a dev identity = %d, want a redirect to sign-in", res2.StatusCode)
	}
}

func TestAWSIsLoadedOnlyWhenConfigNeedsIt(t *testing.T) {
	cfg := devConfig(t)
	cfg.Email.DevKey, cfg.Email.KMSKeyID = "", "alias/moose"
	loaded := 0
	w, err := buildConnect(context.Background(), cfg, quiet, func(context.Context) (aws.Config, error) {
		loaded++
		return aws.Config{Region: "us-east-1"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	if loaded != 1 {
		t.Fatalf("aws config loaded %d times, want once for a KMS key", loaded)
	}

	cfg = devConfig(t)
	cfg.Store.Kind, cfg.Store.DynamoTable = config.StoreDynamo, "moose-email"
	if w, err := buildConnect(context.Background(), cfg, quiet, noAWS); err == nil || !strings.Contains(err.Error(), "aws config") {
		if w != nil {
			w.store.Close()
		}
		t.Fatalf("dynamo without aws: err = %v, want the aws load error", err)
	}
}

func TestGoogleCredentials(t *testing.T) {
	ctx := context.Background()
	const arn = "arn:aws:secretsmanager:us-east-1:1:secret:g"
	good := func(context.Context, string) ([]byte, error) {
		return []byte(`{"client_id":"i","client_secret":"s"}`), nil
	}
	id, sec, err := oauthwire.GoogleCredentials(ctx, config.Email{GoogleSecretARN: arn}, good)
	if err != nil || id != "i" || sec != "s" {
		t.Fatalf("from secret = %q %q %v", id, sec, err)
	}
	id, sec, err = oauthwire.GoogleCredentials(ctx, config.Email{GoogleClientID: "di", GoogleClientSecret: "ds"}, nil)
	if err != nil || id != "di" || sec != "ds" {
		t.Fatalf("from env = %q %q %v", id, sec, err)
	}
	for name, fn := range map[string]oauthwire.SecretFunc{
		"read error":   func(context.Context, string) ([]byte, error) { return nil, errors.New("denied") },
		"not json":     func(context.Context, string) ([]byte, error) { return []byte("plain"), nil },
		"missing keys": func(context.Context, string) ([]byte, error) { return []byte(`{"client_id":"i"}`), nil },
	} {
		if _, _, err := oauthwire.GoogleCredentials(ctx, config.Email{GoogleSecretARN: arn}, fn); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "plain") {
			t.Errorf("%s: error echoes the secret: %v", name, err)
		}
	}
	if _, _, err := oauthwire.GoogleCredentials(ctx, config.Email{GoogleSecretARN: arn}, nil); err == nil {
		t.Error("ARN without a reader accepted")
	}
}

func oauthConfig(t *testing.T) config.Config {
	t.Helper()
	signer, err := receipt.GenerateLocalSigner()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := signer.PublicKeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	cfg := devConfig(t)
	cfg.Email.Owner, cfg.Email.RPID, cfg.Email.ReceiptPublicKey = "pat", "localhost", string(pub)
	cfg.Email.ApproverSecret = strings.Repeat("s", 32)
	return cfg
}

func TestOAuthProtectsMCPAndServesTheAuthorizationServer(t *testing.T) {
	cfg := oauthConfig(t)
	w, err := buildConnect(context.Background(), cfg, quiet, noAWS)
	if err != nil || w == nil || w.oauth == nil {
		t.Fatalf("buildConnect = %v, %v", w, err)
	}
	defer w.store.Close()
	mounts := append([]mount{{connect.Prefix, w.connect.Handler()}}, oauthMounts(w.oauth)...)
	srv := httptest.NewServer(newHandlerAuth("t", w.oauth.Protect, registerTools(w, cfg), mounts...))
	defer srv.Close()

	res, err := http.Post(srv.URL+"/email/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || !strings.Contains(res.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/email/mcp") {
		t.Fatalf("/mcp without a token = %d %q, want 401 pointing at the resource metadata", res.StatusCode, res.Header.Get("WWW-Authenticate"))
	}
	for _, p := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/email/mcp", "/.well-known/oauth-protected-resource"} {
		res, err = http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Errorf("%s = %d, want 200", p, res.StatusCode)
		}
	}
	// register, authorize, poll and token are all routed to the server.
	res, err = http.Post(srv.URL+"/register", "application/json", strings.NewReader(`{"redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Errorf("/register = %d", res.StatusCode)
	}
	for path, want := range map[string]int{"/authorize": 400, "/authorize/poll": 404, "/authorize/continue": 200, "/connect/login/continue": 200, "/token": 405, connect.PagePath: 303} {
		res, err = noRedirect.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, res.StatusCode, want)
		}
	}
	// GET /connect is the accounts page (a login redirect without a session);
	// the old Google-era address and /connect/ redirect to it permanently.
	res, err = noRedirect.Get(srv.URL + "/connect")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/connect/login") {
		t.Errorf("GET /connect = %d %q, want 303 to the login", res.StatusCode, res.Header.Get("Location"))
	}
	for path, want := range map[string]string{"/connect/google": "/connect", "/connect/": "/connect", "/connect/google?connected=a1": "/connect?connected=a1"} {
		res, err = noRedirect.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusMovedPermanently || res.Header.Get("Location") != want {
			t.Errorf("GET %s = %d %q, want 301 to %s", path, res.StatusCode, res.Header.Get("Location"), want)
		}
	}
}

// An approval link opens without a session and shows the account's logo, so the
// deployed wiring must name the owner whose logos are served.
func TestLogoIsServedWithoutASession(t *testing.T) {
	// A dev identity that differs from email.owner owns the accounts, so the
	// logo must be read back under it.
	for _, dev := range []string{"", "alice"} {
		ctx, cfg := context.Background(), oauthConfig(t)
		cfg.DevIdentity = dev
		w, err := buildConnect(ctx, cfg, quiet, noAWS)
		if err != nil {
			t.Fatal(err)
		}
		owner := cmp.Or(dev, cfg.Email.Owner)
		a := store.Account{Owner: owner, ID: "acc_1", Provider: store.ProviderGoogle, ProviderUID: "u1", Address: "a@example.com", Nickname: "a", Status: store.StatusOK}
		if err := w.store.CreateAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
		if err := w.store.SetAccountLogo(ctx, a.Owner, a.ID, []byte("png")); err != nil {
			t.Fatal(err)
		}
		if a, err = w.store.GetAccount(ctx, a.Owner, a.ID); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		w.connect.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/connect/api/accounts/acc_1/logo/"+a.LogoID, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "png" {
			t.Errorf("dev identity %q: %d %q", dev, rec.Code, rec.Body)
		}
		w.store.Close()
	}
}

func TestOAuthNeedsALongServiceSecret(t *testing.T) {
	cfg := oauthConfig(t)
	cfg.Email.ApproverSecret = "short"
	if _, err := buildConnect(context.Background(), cfg, quiet, noAWS); err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("err = %v, want a refusal of a short service secret", err)
	}
}

func TestMCPStaysOpenLocallyWithoutOAuth(t *testing.T) {
	w, err := buildConnect(context.Background(), devConfig(t), quiet, noAWS)
	if err != nil || w.oauth != nil {
		t.Fatalf("oauth must be off when email.owner and friends are unset: %v %v", w, err)
	}
	w.store.Close()
}

func TestCalendarResourceAndGrantButtonFollowTheFlag(t *testing.T) {
	// Off by default: only the email resource, and the page offers no calendar.
	cfg := devConfig(t)
	if got := oauthResources(*cfg.Email); len(got) != 1 || got[0].Path != "/email/mcp" {
		t.Fatalf("resources with calendar off = %+v, want email alone", got)
	}
	// On: both, email first so a request that names no resource still gets email.
	on := *cfg.Email
	on.Calendar.Enabled = true
	if got := oauthResources(on); len(got) != 2 || got[0].Path != "/email/mcp" || got[1].Path != "/calendar/mcp" {
		t.Fatalf("resources with calendar on = %+v", got)
	}

	cfg.DevIdentity = "pat"
	page := func(enabled bool) string {
		c := devConfig(t)
		c.DevIdentity = "pat"
		c.Email.Calendar.Enabled = enabled
		w, err := buildConnect(context.Background(), c, quiet, noAWS)
		if err != nil {
			t.Fatal(err)
		}
		defer w.store.Close()
		srv := httptest.NewServer(w.connect.Handler())
		defer srv.Close()
		res, err := http.Get(srv.URL + connect.PagePath)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	if strings.Contains(page(false), "grant-calendar") || strings.Contains(page(false), "Calendar:") {
		t.Error("the page mentions calendar while email.calendar.enabled is false")
	}
}

// A standalone moose-email serves the shell it hands out, assets included.
func TestStandaloneServesShellAssets(t *testing.T) {
	cfg := devConfig(t)
	cfg.DevIdentity = "pat"
	w, err := buildConnect(context.Background(), cfg, quiet, noAWS)
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	srv := httptest.NewServer(newHandler("t", append([]mount{{connect.Prefix, w.connect.Handler()}}, assetMounts(w)...)...))
	defer srv.Close()
	res, _ := http.Get(srv.URL + connect.PagePath)
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	m := regexp.MustCompile(`src="(/assets/[^"]+\.js)"`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("no script in %s", b)
	}
	js, err := http.Get(srv.URL + string(m[1]))
	if err != nil || js.StatusCode != 200 {
		t.Fatalf("asset = %v, %v", js, err)
	}
	js.Body.Close()
}

// A visit to the bare domain lands on the sign-in page by redirects and
// reaches the approver not once: only the Sign in button creates an approval.
func TestBareDomainVisitCreatesNoApproval(t *testing.T) {
	var hits atomic.Int64
	ap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "unexpected", http.StatusTeapot)
	}))
	defer ap.Close()
	cfg := oauthConfig(t)
	cfg.Email.ApproverURL = ap.URL
	w, err := buildConnect(context.Background(), cfg, quiet, noAWS)
	if err != nil || w == nil || w.oauth == nil {
		t.Fatalf("buildConnect = %v, %v", w, err)
	}
	defer w.store.Close()
	mounts := append([]mount{{connect.Prefix, w.connect.Handler()}}, oauthMounts(w.oauth)...)
	srv := httptest.NewServer(newHandlerAuth("t", w.oauth.Protect, registerTools(w, cfg), mounts...))
	defer srv.Close()

	for range 5 {
		res, err := http.Get(srv.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 || res.Request.URL.Path != connect.LoginPath {
			t.Fatalf("GET / ended at %s with %d, want the sign-in page", res.Request.URL.Path, res.StatusCode)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("GET / reached the approver %d times, want 0", n)
	}
}
