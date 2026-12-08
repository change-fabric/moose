package oauthas_test

import (
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/oauthas"
)

// The sign-in page approves in place: the passkey button stays in this tab
// (no new tab, no window.open), runs the ceremony against the approval page's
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
		if strings.Contains(page, `target="_blank"`) || strings.Contains(page, "window.open") {
			t.Errorf("%s: the sign-in page opens a new tab or window", name)
		}
		for _, want := range []string{`id="passkey"`, `/begin"`, `/finish"`, "navigator.credentials.get", "window.location.replace(j.redirect)",
			"@media (hover:hover) and (pointer:fine) and (min-width:40rem){.alt{display:flex}}"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: page lacks %q", name, want)
			}
		}
	}
	if !strings.Contains(body, "?continue=%2fauthorize%2fcontinue") {
		t.Errorf("authorize: the fallback link does not continue at %s", oauthas.ContinuePath)
	}
	if !strings.Contains(login, "?continue=%2fconnect%2flogin%2fcontinue") {
		t.Errorf("login: the fallback link does not continue at %s", oauthas.LoginContinuePath)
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
