package oauthas_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/oauthas"
	"github.com/change-fabric/moose/internal/webui"
)

// The sign-in page approves in place: the passkey button stays in this tab
// (no window.open), runs the ceremony against the approval page's
// begin and finish endpoints, and falls back to the approval page with a
// continue path that brings the owner back here. The QR card shows only on a
// computer.
func TestSignInPageApprovesInPlaceWithoutANewTab(t *testing.T) {
	e := newEnv(t)
	clientID := e.register()
	_, challenge := pkce()
	_, body := e.get(e.browser(), e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: challenge}))
	_, login := e.get(e.browser(), e.base+oauthas.LoginPath)
	for name, page := range map[string]string{"authorize": body, "login": login} {
		if strings.Contains(page, "window.open") {
			t.Errorf("%s: the sign-in page opens a window", name)
		}
		for _, want := range []string{`id="passkey"`, "/begin", "/finish", "navigator.credentials.get", "window.location.replace(j.redirect)",
			// begin names the request and the payload hash the page was made for.
			`data-id="`, `data-sha="`, "items:[{id:pk.dataset.id,payload_sha256:pk.dataset.sha}]",
			"@media (hover:hover) and (pointer:fine) and (min-width:40rem){.alt{display:flex}}",
			// The same sign-in layout as the queue sign-in (internal/approver).
			webui.SignIn, `<main class="signin">`, `<p class="lead">`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: page lacks %q", name, want)
			}
		}
	}
}

// On the approver's own origin the fallback stays in this tab and carries the
// continue path; an approver on another origin opens in a new tab so this page
// keeps polling.
func TestSignInLinkStaysInTheTabOnlyOnTheSameOrigin(t *testing.T) {
	href, newTab := oauthas.SignInLink("https://moose.example", "https://moose.example/approve/r/apr_1", oauthas.ContinuePath)
	if newTab || href != "https://moose.example/approve/r/apr_1?continue=%2Fauthorize%2Fcontinue" {
		t.Errorf("same origin = %q new tab %v", href, newTab)
	}
	href, newTab = oauthas.SignInLink("https://moose.example", "https://approve.example/approve/r/apr_1", oauthas.LoginContinuePath)
	if !newTab || strings.Contains(href, "continue") {
		t.Errorf("other origin = %q new tab %v", href, newTab)
	}
}

// The continue page finishes an approved sign-in in the tab that started it:
// it polls at once and the poll answers with the redirect.
func TestContinuePageFinishesAnApprovedSignIn(t *testing.T) {
	e := newEnv(t)
	clientID := e.register()
	_, challenge := pkce()
	b := e.browser()
	e.get(b, e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: challenge}))
	e.ap.approve(t, e.ap.last().id)

	res, page := e.get(b, e.base+oauthas.ContinuePath)
	wantStatus(t, "continue", res.StatusCode, 200)
	if strings.Contains(page, `id="passkey"`) || strings.Contains(page, `id="alt"`) || !strings.Contains(page, `\/authorize\/poll`) {
		t.Fatalf("continue page is not a resume page:\n%s", page)
	}
	if status, p := e.poll(b); status != 200 || p.Status != "approved" || !strings.HasPrefix(p.Redirect, claudeRedir) {
		t.Fatalf("poll after continue = %d %+v", status, p)
	}

	res, page = e.get(e.browser(), e.base+oauthas.LoginContinuePath)
	wantStatus(t, "login continue", res.StatusCode, 200)
	if !strings.Contains(page, `\/connect\/login\/poll`) {
		t.Fatalf("login continue page does not poll the login:\n%s", page)
	}
}

func hasSession(e *env, b *http.Client) bool {
	u, _ := url.Parse(e.base + "/connect")
	for _, c := range b.Jar.Cookies(u) {
		if c.Name == oauthas.DashboardCookie {
			return true
		}
	}
	return false
}

// Same-tab fallback (TestSignInLinkStaysInTheTabOnlyOnTheSameOrigin covers the button): the
// owner approves on the approval page, which forwards to the continue page, and the
// continue page's poll issues the session and redirects to the accounts page.
func TestFallbackContinueIssuesTheSession(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	e.startLogin(b)
	e.ap.approve(t, e.ap.last().id)
	res, _ := e.get(b, e.base+oauthas.LoginContinuePath)
	wantStatus(t, "continue", res.StatusCode, 200)
	if status, p := e.loginPoll(b); status != 200 || p.Status != "approved" || p.Redirect != "/connect" {
		t.Fatalf("poll after continue = %d %+v", status, p)
	}
	if !hasSession(e, b) {
		t.Fatal("no session after an approved fallback")
	}
}

// A denied sign-in creates no session, whether polled from the sign-in page or
// the continue page, and the transaction cannot complete afterwards. The page
// says "Sign-in denied" and offers Start again.
func TestDeniedSignInCreatesNoSession(t *testing.T) {
	for _, from := range []string{oauthas.LoginPath, oauthas.LoginContinuePath} {
		e := newEnv(t)
		b := e.browser()
		_, page := e.get(b, e.base+oauthas.LoginPath)
		e.postStart(b, e.base)
		for _, want := range []string{"Sign-in denied. No session was created.", `id="restart"`, `href="/connect/login"`} {
			if !strings.Contains(page, want) {
				t.Fatalf("sign-in page lacks %q", want)
			}
		}
		e.ap.setStatus(e.ap.last().id, "denied")
		if from == oauthas.LoginContinuePath {
			e.get(b, e.base+from)
		}
		if status, p := e.loginPoll(b); status != 200 || p.Status != "denied" || p.Redirect != "" {
			t.Fatalf("%s: denied poll = %d %+v", from, status, p)
		}
		if hasSession(e, b) {
			t.Fatalf("%s: a denied sign-in set a session", from)
		}
		e.ap.approve(t, e.ap.last().id)
		if status, p := e.loginPoll(b); status != 404 || p.Redirect != "" || hasSession(e, b) {
			t.Fatalf("%s: poll after denial = %d %+v", from, status, p)
		}
	}

	// An OAuth sign-in: no redirect and no code.
	e := newEnv(t)
	clientID := e.register()
	_, challenge := pkce()
	b := e.browser()
	_, page := e.get(b, e.authorizeURL(authParams{clientID: clientID, redirect: claudeRedir, challenge: challenge}))
	if !strings.Contains(page, "Start again from the application.") || strings.Contains(page, `id="restart"`) {
		t.Fatal("OAuth sign-in page does not point back to the application")
	}
	e.ap.setStatus(e.ap.last().id, "denied")
	if status, p := e.poll(b); status != 200 || p.Status != "denied" || p.Redirect != "" {
		t.Fatalf("denied OAuth poll = %d %+v", status, p)
	}
}

// Any MCP client can land on the paste step, so its wording names none of
// them and quotes no one client's prompt.
func TestPasteStepWorksForAnyClient(t *testing.T) {
	e := newEnv(t)
	_, challenge := pkce()
	_, page := e.get(e.browser(), e.authorizeURL(authParams{clientID: e.registerNamed("pi"), redirect: loopbackRedr, challenge: challenge}))
	_, rest, ok := strings.Cut(page, `<section id="paste"`)
	if !ok {
		t.Fatal("no paste step on the sign-in page")
	}
	paste, _, _ := strings.Cut(rest, "</section>")
	for _, want := range []string{"Finish in the app you are signing in from", "Copy sign-in URL", "The app is on this computer", fmt.Sprintf("expires in %d seconds", int(oauthas.CodeTTL.Seconds()))} {
		if !strings.Contains(paste, want) {
			t.Errorf("paste step is missing %q", want)
		}
	}
	for _, bad := range []string{"Claude", "Codex", "URL &gt;"} {
		if strings.Contains(paste, bad) {
			t.Errorf("paste step names one client: %q", bad)
		}
	}
}
