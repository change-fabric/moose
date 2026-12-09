package approver_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/pages"
	"github.com/change-fabric/moose/internal/webui"
)

// withShell serves the approver pages with the embedded React bundle, the way
// moose-approver does.
func (h *harness) withShell() {
	h.t.Helper()
	bundle, err := webui.Embedded()
	if err != nil {
		h.t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(api.Prefix, (&api.Server{Store: h.st, Owner: owner, BaseURL: origin, Secret: h.secret, Now: h.clock}).Handler())
	mux.Handle("/approve/", (&pages.Server{
		Store: h.st, WebAuthn: h.wa, Signer: h.signer, RPID: rpID, Origin: origin, Owner: owner,
		Guard: h.guard, Bundle: bundle, Now: h.clock,
	}).Handler())
	h.handler = h.guard.Middleware(mux)
}

func TestQueueServesShell(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.withShell()
	ws := h.queueLogin()
	for _, path := range []string{"/approve/queue", "/approve/queue/history"} {
		r := h.get(path, ws)
		if r.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, r.Code, r.Body)
		}
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") || r.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: content type %q, cache %q", path, r.Header.Get("Content-Type"), r.Header.Get("Cache-Control"))
		}
		if !strings.Contains(r.Body, `<div id="root">`) || !strings.Contains(r.Body, `<script type="module" src="/assets/`) {
			t.Errorf("%s is not the shell:\n%s", path, r.Body)
		}
		csp := r.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") {
			t.Errorf("%s: CSP %q", path, csp)
		}
		if strings.Contains(r.Body, "apr_") {
			t.Errorf("%s embeds request data; it comes from the API", path)
		}
	}
}

func TestQueueSignedOutIsSignInNotShell(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.withShell()
	for _, path := range []string{"/approve/queue", "/approve/queue/history"} {
		r := h.get(path)
		if r.Code != http.StatusUnauthorized {
			t.Fatalf("%s signed out: %d", path, r.Code)
		}
		if strings.Contains(r.Body, `<div id="root">`) || !strings.Contains(r.Body, `id="login"`) {
			t.Errorf("%s signed out is not the Go sign-in:\n%s", path, r.Body)
		}
	}
}

func TestSignInNamesMooseAndCentersOnePasskeyButton(t *testing.T) {
	h := newHarness(t)
	r := h.get("/approve/queue")
	if r.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", r.Code)
	}
	for _, want := range []string{
		`<title>Sign in to moose`, `<h1>Sign in to moose</h1>`, `<main id="main" class="signin"`,
		webui.SignIn, `<p class="lead">Sign in with your passkey to see pending approvals.</p>`,
	} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("sign-in page lacks %s", want)
		}
	}
	if n := strings.Count(r.Body, `<button`); n != 1 {
		t.Errorf("%d buttons on the sign-in page, want the passkey button alone", n)
	}
	if strings.Contains(r.Body, "Approval queue") {
		t.Error("the sign-in page still calls itself the approval queue")
	}
}

// A dead enrollment link is not a dead end: it says why in plain words, offers
// the way back to approvals, and sets the command apart as code with where to
// run it.
func TestInvalidEnrollmentLinkOffersAWayForward(t *testing.T) {
	h := newHarness(t)
	r := h.get("/approve/register/bogus")
	if r.Code != http.StatusNotFound {
		t.Fatalf("bogus enrollment link: %d", r.Code)
	}
	for _, want := range []string{
		`<h1>Link not valid</h1>`,
		`<a class="btn primary" href="/approve/queue">Go to approvals</a>`,
		`<pre class="cmd" tabindex="0"><code>moose-approver enroll</code></pre>`,
		"On the machine where moose-approver runs",
	} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("invalid enrollment page lacks %s", want)
		}
	}
	if strings.Contains(r.Body, "Run moose-approver enroll for a new one") {
		t.Error("the command still sits in the sentence")
	}
}

