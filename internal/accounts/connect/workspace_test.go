package connect_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/workspace/session"
)

func (r *rig) cookieNamed(name string) *http.Cookie {
	u, _ := url.Parse(r.app.URL + "/")
	for _, c := range r.client.Jar.Cookies(u) {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (r *rig) sid() string {
	r.t.Helper()
	c := r.cookieNamed(session.CookieName)
	if c == nil {
		r.t.Fatal("no workspace cookie")
	}
	claims, err := r.guard.Manager.Parse(c.Value)
	if err != nil {
		r.t.Fatal(err)
	}
	return claims.SID
}

func TestRevocationCheckUnreachableFailsClosed(t *testing.T) {
	r := newRig(t)
	r.seed("Work", "w@x.example", 0, store.StatusOK)
	if res, _ := r.get(connect.PagePath); res.StatusCode != http.StatusOK {
		t.Fatalf("signed-in page = %d", res.StatusCode)
	}
	csrf := r.csrf()
	r.revs.down.Store(true)
	res, body := r.get(connect.PagePath)
	if res.StatusCode != http.StatusUnauthorized || strings.Contains(body, "w@x.example") {
		t.Fatalf("page with the revocation check down = %d, want 401 with no account data", res.StatusCode)
	}
	res, _ = r.postRaw(connect.StartPath, url.Values{"csrf": {csrf}}, nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST with the revocation check down = %d, want 401", res.StatusCode)
	}
	// No grace: once reachable again the same cookie works.
	r.revs.down.Store(false)
	if res, _ := r.get(connect.PagePath); res.StatusCode != http.StatusOK {
		t.Fatalf("after recovery = %d", res.StatusCode)
	}
}

func TestEveryAuthenticatedRequestChecksRevocation(t *testing.T) {
	r := newRig(t)
	r.seed("Work", "w@x.example", 0, store.StatusOK)
	r.get(connect.PagePath)
	before := r.revs.reads.Load()
	for i := 0; i < 3; i++ {
		r.get(connect.PagePath)
	}
	if got := r.revs.reads.Load() - before; got != 3 {
		t.Fatalf("3 requests made %d revocation reads, want 3 (no caching)", got)
	}
}

func TestLegacyCookiesRejected(t *testing.T) {
	r := newRig(t)
	r.seed("Work", "w@x.example", 0, store.StatusOK)
	r.logout()
	u, _ := url.Parse(r.app.URL)
	// A live pre-workspace dashboard session in the store, presented as the old cookie.
	if err := r.st.CreateSession(context.Background(), store.Session{Hash: store.HashSecret("mds_live"),
		Kind: store.SessionDashboard, Owner: owner, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r.client.Jar.SetCookies(u, []*http.Cookie{
		{Name: session.LegacyDashboardCookie, Value: "mds_live", Path: "/"},
		{Name: session.LegacyQueueCookie, Value: "x.y", Path: "/"},
	})
	res, body := r.get(connect.PagePath)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != connect.LoginPath || strings.Contains(body, "w@x.example") {
		t.Fatalf("legacy cookies opened the page: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestSignOutFailsWhenRevocationNotWritten(t *testing.T) {
	r := newRig(t)
	r.seed("Work", "w@x.example", 0, store.StatusOK)
	sid := r.sid()
	csrf := r.csrf()
	r.revs.down.Store(true)
	res, body := r.postRaw(connect.SignOutPath, url.Values{"csrf": {csrf}}, nil)
	if res.StatusCode == http.StatusSeeOther || res.StatusCode < 500 {
		t.Fatalf("sign out with the write failing = %d, want an error, not the signed-out redirect", res.StatusCode)
	}
	for _, want := range []string{"Sign-out not finished", "Retry sign out", `action="/connect/signout"`} {
		if !strings.Contains(body, want) {
			t.Errorf("not-finished page lacks %q", want)
		}
	}
	r.revs.down.Store(false)
	if rev, _ := r.st.WorkspaceSessionRevoked(context.Background(), sid); rev {
		t.Fatal("the row was written although the write failed")
	}
}

func TestFailedSignOutSetsPendingRevocationCookie(t *testing.T) {
	r := newRig(t)
	sid := r.sid()
	csrf := r.csrf()
	r.revs.down.Store(true)
	res, _ := r.postRaw(connect.SignOutPath, url.Values{"csrf": {csrf}}, nil)
	var pending, cleared *http.Cookie
	for _, c := range res.Cookies() {
		switch c.Name {
		case session.PendingCookieName:
			pending = c
		case session.CookieName:
			cleared = c
		}
	}
	if pending == nil || !slices.Equal(r.guard.Manager.ParsePending(pending.Value), []string{sid}) || !pending.HttpOnly || pending.SameSite != http.SameSiteStrictMode ||
		pending.Path != "/" || pending.MaxAge != session.PendingMaxAge {
		t.Fatalf("pending cookie = %+v (sid %s)", pending, sid)
	}
	if cleared == nil || cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Fatalf("session cookie was not cleared: %+v", cleared)
	}
	// The browser is signed out locally even though nothing was written.
	if res, _ := r.get(connect.PagePath); res.StatusCode == http.StatusOK {
		t.Fatal("the page still opens after a failed sign out")
	}
}

func TestPendingRevocationRetriedOnNextRequest(t *testing.T) {
	r := newRig(t)
	sid := r.sid()
	csrf := r.csrf()
	r.revs.down.Store(true)
	r.postRaw(connect.SignOutPath, url.Values{"csrf": {csrf}}, nil)
	// Still down: the next request retries, fails, and keeps the cookie.
	res, body := r.get(connect.PagePath)
	if !strings.Contains(body, "Sign-out not finished") {
		t.Fatalf("a signed-out browser with a pending revocation sees %d %q", res.StatusCode, body)
	}
	if r.cookieNamed(session.PendingCookieName) == nil {
		t.Fatal("the pending cookie was dropped before the write succeeded")
	}
	// Recovered: any request, even one that needs no session, writes the row and drops the cookie.
	r.revs.down.Store(false)
	r.get(connect.SignedOutPath)
	if rev, err := r.st.WorkspaceSessionRevoked(context.Background(), sid); err != nil || !rev {
		t.Fatalf("the pending revocation was not retried: %v %v", rev, err)
	}
	if r.cookieNamed(session.PendingCookieName) != nil {
		t.Fatal("the pending cookie survived a successful write")
	}
}

func TestSignOutRetryFinishesIt(t *testing.T) {
	r := newRig(t)
	sid := r.sid()
	csrf := r.csrf()
	r.revs.down.Store(true)
	r.postRaw(connect.SignOutPath, url.Values{"csrf": {csrf}}, nil)
	r.revs.down.Store(false)
	res, _ := r.postRaw(connect.SignOutPath, url.Values{"csrf": {csrf}}, nil)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != connect.SignedOutPath {
		t.Fatalf("retry = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if rev, _ := r.st.WorkspaceSessionRevoked(context.Background(), sid); !rev {
		t.Fatal("retry did not write the revocation row")
	}
}

func TestSignOutClearsLegacyCookies(t *testing.T) {
	r := newRig(t)
	res, _ := r.post(connect.SignOutPath, nil)
	got := map[string]bool{}
	for _, c := range res.Cookies() {
		if c.MaxAge < 0 {
			got[c.Name] = true
		}
	}
	for _, n := range []string{session.CookieName, session.LegacyDashboardCookie, session.LegacyQueueCookie, session.CSRFCookieName} {
		if !got[n] {
			t.Errorf("sign out did not expire %s: %v", n, res.Header.Values("Set-Cookie"))
		}
	}
}

func TestInternalSessionAPIRequiresHMAC(t *testing.T) {
	r := newRig(t)
	sid := r.sid()
	path := session.ServicePrefix + sid
	do := func(method, path string, body []byte, sign bool, secret []byte) (int, string) {
		req, _ := http.NewRequest(method, r.app.URL+path, bytes.NewReader(body))
		if sign {
			ts := time.Now().Unix()
			req.Header.Set(api.HeaderTimestamp, strconv.FormatInt(ts, 10))
			req.Header.Set(api.HeaderSignature, api.Sign(secret, method, req.URL.RequestURI(), ts, body))
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, _ := do("GET", path, nil, false, nil); code != http.StatusUnauthorized {
		t.Fatalf("unsigned = %d", code)
	}
	if code, _ := do("GET", path, nil, true, []byte(strings.Repeat("x", 40))); code != http.StatusUnauthorized {
		t.Fatalf("wrong key = %d", code)
	}
	if code, body := do("GET", path, nil, true, r.secret); code != 200 || !strings.Contains(body, `"revoked":false`) {
		t.Fatalf("signed read = %d %s", code, body)
	}
	if code, _ := do("POST", path+"/revoke", []byte(`{"until":`+strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)+`}`), true, r.secret); code != 200 {
		t.Fatalf("signed revoke = %d", code)
	}
	if code, body := do("GET", path, nil, true, r.secret); code != 200 || !strings.Contains(body, `"revoked":true`) {
		t.Fatalf("read after revoke = %d %s", code, body)
	}
	if code, _ := do("GET", session.ServicePrefix+"not-a-sid", nil, true, r.secret); code != http.StatusBadRequest {
		t.Fatalf("bad sid = %d", code)
	}
}

// The session carries an owner and a sid, nothing provider-shaped: it behaves
// the same on a deployment with Microsoft enabled as on a Google-only one.
func TestWorkspaceSessionIsTheSameWithMicrosoftEnabled(t *testing.T) {
	m := newMSRig(t)
	sid := m.sid()
	if res, _ := m.get(connect.PagePath); res.StatusCode != http.StatusOK {
		t.Fatalf("page = %d", res.StatusCode)
	}
	m.revs.down.Store(true)
	if res, _ := m.get(connect.PagePath); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revocation unreachable = %d, want 401", res.StatusCode)
	}
	m.revs.down.Store(false)
	res, _ := m.post(connect.SignOutPath, nil)
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign out = %d", res.StatusCode)
	}
	if rev, _ := m.st.WorkspaceSessionRevoked(context.Background(), sid); !rev {
		t.Fatal("sign out wrote no revocation row")
	}
}
