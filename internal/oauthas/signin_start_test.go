package oauthas_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/oauthas"
)

func (f *fakeApprover) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.order)
}

// Loading the sign-in page creates no approval, however often it is loaded:
// only the Sign in button does.
func TestLoginPageCreatesNoApproval(t *testing.T) {
	e := newEnv(t)
	for range 50 {
		res, body := e.get(e.browser(), e.base+oauthas.LoginPath)
		wantStatus(t, "login page", res.StatusCode, 200)
		if strings.Contains(body, "/approve/r/") {
			t.Fatal("the sign-in page links an approval before Sign in was pressed")
		}
	}
	if n := e.ap.count(); n != 0 {
		t.Fatalf("%d approvals created by page loads, want 0", n)
	}
	if res, _ := e.startLogin(e.browser()); res.StatusCode != 200 || e.ap.count() != 1 {
		t.Fatalf("Sign in = %d, creates %d; want 200 and 1", res.StatusCode, e.ap.count())
	}
}

// A sign-in start must come from this origin's page: right Origin, the page's
// CSRF token, and no cross-site fetch. A refused start creates nothing.
func TestLoginStartNeedsSameOriginAndCSRF(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	e.get(b, e.base+oauthas.LoginPath)
	post := func(origin, csrf, site string) int {
		req, _ := http.NewRequest(http.MethodPost, e.base+oauthas.LoginPath, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if csrf != "" {
			req.Header.Set("X-Moose-CSRF", csrf)
		}
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		res, err := b.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	u, _ := url.Parse(e.base + oauthas.LoginPath)
	token := ""
	for _, c := range b.Jar.Cookies(u) {
		if c.Name == "moose_login_csrf" {
			token = c.Value
		}
	}
	if token == "" {
		t.Fatal("the sign-in page set no CSRF cookie")
	}
	for name, c := range map[string][3]string{
		"no origin":    {"", token, ""},
		"other origin": {"https://evil.example", token, ""},
		"no token":     {e.base, "", ""},
		"wrong token":  {e.base, strings.Repeat("x", 43), ""},
		"cross-site":   {e.base, token, "cross-site"},
	} {
		if got := post(c[0], c[1], c[2]); got != http.StatusForbidden {
			t.Errorf("%s: start = %d, want 403", name, got)
		}
	}
	if n := e.ap.count(); n != 0 {
		t.Fatalf("refused starts created %d approvals", n)
	}
	if got := post(e.base, token, "same-origin"); got != 200 {
		t.Fatalf("same-origin start = %d", got)
	}
}

// The same browser pressing Sign in again gets its pending approval back.
func TestLoginStartCollapsesOntoThePendingApproval(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	for range 5 {
		if res, _ := e.startLogin(b); res.StatusCode != 200 {
			t.Fatalf("start = %d", res.StatusCode)
		}
	}
	if n := e.ap.count(); n != 1 {
		t.Fatalf("5 starts from one browser created %d approvals, want 1", n)
	}
	// Once it is decided, a new start creates a new one.
	e.ap.setStatus(e.ap.last().id, "denied")
	e.startLogin(b)
	if n := e.ap.count(); n != 2 {
		t.Fatalf("a start after denial: %d approvals, want 2", n)
	}
}

// Anonymous starts from one address are bounded by the per-IP limit.
func TestLoginStartIsRateLimitedPerIP(t *testing.T) {
	e := newEnv(t)
	limited := 0
	for range 3 * oauthas.DefaultLimits.SignInPerIP {
		res, _ := e.startLogin(e.browser())
		if res.StatusCode == http.StatusTooManyRequests {
			limited++
		}
	}
	if n := e.ap.count(); n != oauthas.DefaultLimits.SignInPerIP || limited != 2*oauthas.DefaultLimits.SignInPerIP {
		t.Fatalf("created %d, limited %d; want %d created", n, limited, oauthas.DefaultLimits.SignInPerIP)
	}
}

// /authorize is a GET by protocol, so it is bounded instead: per IP, and it
// collapses a repeat from the same browser for the same client and redirect.
func TestAuthorizeIsRateLimitedPerIP(t *testing.T) {
	e := newEnv(t)
	clientID := e.register()
	_, challenge := pkce()
	limited := 0
	for range 3 * oauthas.DefaultLimits.SignInPerIP {
		res, _ := e.get(e.browser(), e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: challenge}))
		if res.StatusCode == http.StatusTooManyRequests {
			limited++
		}
	}
	if n := e.ap.count(); n != oauthas.DefaultLimits.SignInPerIP || limited != 2*oauthas.DefaultLimits.SignInPerIP {
		t.Fatalf("created %d, limited %d", n, limited)
	}
}

func TestAuthorizeCollapsesARepeatAndTheLatestAttemptCompletes(t *testing.T) {
	e := newEnv(t)
	clientID := e.register()
	b := e.browser()
	_, first := pkce()
	e.get(b, e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: first, state: "one"}))
	_, second := pkce()
	res, _ := e.get(b, e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: second, state: "two"}))
	wantStatus(t, "repeat authorize", res.StatusCode, 200)
	if n := e.ap.count(); n != 1 {
		t.Fatalf("a repeat authorize created %d approvals, want 1", n)
	}
	// A different redirect is a different sign-in.
	e.get(b, e.authorizeURL(authParams{clientID: clientID, redirect: loopbackRedr, challenge: second}))
	if n := e.ap.count(); n != 2 {
		t.Fatalf("another redirect: %d approvals, want 2", n)
	}
	// The collapsed approval completes the latest attempt: its state and PKCE.
	b2 := e.browser()
	e.get(b2, e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: first, state: "one"}))
	v2, c2 := pkce()
	e.get(b2, e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: c2, state: "two"}))
	e.ap.approve(t, e.ap.last().id)
	_, p := e.poll(b2)
	u, err := url.Parse(p.Redirect)
	if err != nil || u.Query().Get("state") != "two" {
		t.Fatalf("poll = %+v, want the latest state", p)
	}
	if status, tok := e.token(codeForm(clientID, claudeRedir, u.Query().Get("code"), v2)); status != 200 || tok.Access == "" {
		t.Fatalf("token with the latest verifier = %d %+v", status, tok)
	}
}

// When the approver refuses because too many sign-ins are open, both entry
// points answer 429 and create nothing.
func TestSignInCapAnswers429(t *testing.T) {
	e := newEnv(t)
	clientID := e.register()
	e.ap.createErr = &api.Error{Status: http.StatusTooManyRequests, Code: "too_many_sign_ins"}
	if res, _ := e.startLogin(e.browser()); res.StatusCode != http.StatusTooManyRequests {
		t.Errorf("login start = %d, want 429", res.StatusCode)
	}
	_, challenge := pkce()
	if res, body := e.get(e.browser(), e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: challenge})); res.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "Too many sign-ins") {
		t.Errorf("authorize = %d, want 429", res.StatusCode)
	}
}

// Open registration is bounded per IP.
func TestRegisterIsRateLimitedPerIP(t *testing.T) {
	e := newEnv(t)
	for range oauthas.DefaultLimits.RegisterPerIP {
		e.register()
	}
	res, err := http.Post(e.base+"/register", "application/json", strings.NewReader(`{"redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("registration past the limit = %d, want 429", res.StatusCode)
	}
}

// A repeat /authorize can replace the transaction between a poll's load and
// its take. The poll completes the transaction it took, so the code carries
// the replacement's state and PKCE challenge.
func TestPollCompletesTheTransactionItTakes(t *testing.T) {
	e := newEnv(t)
	clientID := e.register()
	b := e.browser()
	_, first := pkce()
	e.get(b, e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: first, state: "one"}))
	e.ap.approve(t, e.ap.last().id)
	verifier, second := pkce()
	e.beforeTake = func(hash string) {
		ctx := context.Background()
		old, err := e.st.TakeAuthTxn(ctx, hash, e.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		old.State, old.CodeChallenge = "two", second
		if err := e.st.PutAuthTxn(ctx, old); err != nil {
			t.Fatal(err)
		}
	}
	_, p := e.poll(b)
	u, err := url.Parse(p.Redirect)
	if err != nil || u.Query().Get("state") != "two" {
		t.Fatalf("poll = %+v, want the replacement's state", p)
	}
	if status, tok := e.token(codeForm(clientID, claudeRedir, u.Query().Get("code"), verifier)); status != 200 || tok.Access == "" {
		t.Fatalf("token with the replacement's verifier = %d %+v", status, tok)
	}
}
