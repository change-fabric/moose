package connect_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/store"
)

func TestSignOutNeedsAPostWithTheCSRFToken(t *testing.T) {
	r := newRig(t)
	r.login(owner)
	r.seed("Work", "w@x.example", 0, store.StatusOK)
	if _, body := r.get(connect.PagePath); !strings.Contains(body, `action="/connect/signout"`) || !strings.Contains(body, ">Sign out</button>") {
		t.Fatal("the accounts page header has no Sign out form")
	}
	if res, _ := r.get(connect.SignOutPath); res.StatusCode == http.StatusSeeOther && res.Header.Get("Location") == connect.SignedOutPath {
		t.Fatal("a GET signed the owner out")
	}
	good := r.csrf()
	for name, c := range map[string]struct {
		form url.Values
		hdr  map[string]string
	}{
		"no token":       {url.Values{}, nil},
		"wrong token":    {url.Values{"csrf": {"nope"}}, nil},
		"foreign origin": {url.Values{"csrf": {good}}, map[string]string{"Origin": "https://evil.example"}},
	} {
		if res, _ := r.postRaw(connect.SignOutPath, c.form, c.hdr); res.StatusCode != http.StatusForbidden {
			t.Errorf("%s: sign out = %d, want 403", name, res.StatusCode)
		}
	}
	if res, _ := r.get(connect.PagePath); res.StatusCode != http.StatusOK {
		t.Fatalf("a refused sign out ended the session: %d", res.StatusCode)
	}
}

func TestSignOutRevokesTheSessionAndExpiresTheCookie(t *testing.T) {
	r := newRig(t)
	r.login(owner)
	r.seed("Work", "w@x.example", 0, store.StatusOK)
	res, _ := r.post(connect.SignOutPath, nil)
	r.wantStatus(res, http.StatusSeeOther)
	if res.Header.Get("Location") != connect.SignedOutPath {
		t.Fatalf("sign out redirects to %q", res.Header.Get("Location"))
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
	expired := false
	for _, c := range res.Cookies() {
		if c.Name == connect.SessionCookie && c.MaxAge < 0 && c.Value == "" {
			expired = true
		}
	}
	if !expired {
		t.Errorf("the session cookie is not expired: %v", res.Header.Values("Set-Cookie"))
	}
	sess, err := r.st.GetSession(context.Background(), store.HashSecret("session-token-"+owner))
	if err != nil || !sess.Revoked {
		t.Fatalf("the server-side session is not revoked: %+v %v", sess, err)
	}
	// Even with the old cookie replayed, the accounts page sends to sign-in.
	res, body := r.get(connect.PagePath)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != connect.LoginPath || strings.Contains(body, "w@x.example") {
		t.Fatalf("after sign out the page = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	res, body = r.get(connect.SignedOutPath)
	if res.StatusCode != http.StatusOK || !strings.Contains(body, "Signed out") || strings.Contains(body, "w@x.example") {
		t.Fatalf("signed-out page = %d", res.StatusCode)
	}
}
