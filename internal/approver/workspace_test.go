package approver_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/workspace/session"
)

// emailGuard is moose-email's side of the same session: the same key, reading
// the revocation store directly.
func (h *harness) emailGuard() *session.Guard {
	mgr, _ := session.NewManager(h.secret)
	mgr.Now = h.clock
	return &session.Guard{Manager: mgr, Revocations: h.rev}
}

func (h *harness) signOutCall(c *http.Cookie, extra ...*http.Cookie) resp {
	h.t.Helper()
	hdr := map[string]string{"Cookie": c.Name + "=" + c.Value}
	for _, e := range extra {
		hdr["Cookie"] += "; " + e.Name + "=" + e.Value
	}
	return h.do(http.MethodPost, "/approve/queue/signout", nil, hdr)
}

func authedOn(g *session.Guard, c *http.Cookie) error {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(c)
	_, err := g.Authenticate(httptest.NewRecorder(), r)
	return err
}

func TestSignOutRevokesOnBothLambdas(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	email := h.emailGuard()

	// A session minted by the approver sign-in works on moose-email.
	c1 := h.queueLogin()
	if err := authedOn(email, c1); err != nil {
		t.Fatalf("the approver's session on moose-email: %v", err)
	}
	// Signed out from the approver, it is dead on both.
	if r := h.signOutCall(c1); r.Code != http.StatusOK {
		t.Fatalf("sign out = %d %s", r.Code, r.Body)
	}
	if err := authedOn(email, c1); err != session.ErrRevoked {
		t.Fatalf("moose-email accepts a session signed out on the approver: %v", err)
	}
	if r := h.get("/approve/queue", c1); r.Code != http.StatusUnauthorized {
		t.Fatalf("approver queue after sign out = %d", r.Code)
	}

	// A session minted by moose-email, signed out there, is dead on the approver.
	w := httptest.NewRecorder()
	if _, err := email.Start(w, nil, owner); err != nil {
		t.Fatal(err)
	}
	c2 := w.Result().Cookies()[0]
	if r := h.get("/approve/queue", c2); r.Code != http.StatusOK {
		t.Fatalf("a moose-email session on the approver queue = %d", r.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/connect/signout", nil)
	req.AddCookie(c2)
	if err := email.SignOut(httptest.NewRecorder(), req); err != nil {
		t.Fatal(err)
	}
	if r := h.get("/approve/queue", c2); r.Code != http.StatusUnauthorized {
		t.Fatalf("approver queue after sign out on moose-email = %d", r.Code)
	}
}

func TestApproverRejectsRevokedSession(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	c := h.queueLogin()
	claims, err := h.guard.Manager.Parse(c.Value)
	if err != nil {
		t.Fatal(err)
	}
	if r := h.get("/approve/queue", c); r.Code != http.StatusOK {
		t.Fatalf("live session = %d", r.Code)
	}
	if err := h.rev.Revoke(context.Background(), claims.SID, claims.AbsoluteExpiry()); err != nil {
		t.Fatal(err)
	}
	if r := h.get("/approve/queue", c); r.Code != http.StatusUnauthorized || !strings.Contains(r.Body, "Sign in with passkey") {
		t.Fatalf("revoked session = %d", r.Code)
	}
}

func TestEveryApproverRequestChecksRevocation(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	c := h.queueLogin()
	h.rev.mu.Lock()
	before := h.rev.reads
	h.rev.mu.Unlock()
	for i := 0; i < 3; i++ {
		h.get("/approve/queue", c)
	}
	h.rev.mu.Lock()
	got := h.rev.reads - before
	h.rev.mu.Unlock()
	if got != 3 {
		t.Fatalf("3 requests made %d revocation reads, want 3 (no caching)", got)
	}
}

func TestRevocationCheckUnreachableFailsClosed(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	c := h.queueLogin()
	if r := h.get("/approve/queue", c); r.Code != http.StatusOK {
		t.Fatalf("live session = %d", r.Code)
	}
	h.emailDown.Store(true)
	if r := h.get("/approve/queue", c); r.Code != http.StatusUnauthorized || strings.Contains(r.Body, "Nothing is waiting") {
		t.Fatalf("queue with moose-email unreachable = %d, want 401 and no queue", r.Code)
	}
	// No grace window: the answer is not remembered either way.
	h.emailDown.Store(false)
	if r := h.get("/approve/queue", c); r.Code != http.StatusOK {
		t.Fatalf("after recovery = %d", r.Code)
	}
	// A guard with no way to ask is closed too.
	empty := &session.Guard{Manager: h.guard.Manager}
	if err := authedOn(empty, c); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("a guard without a revocation store: %v", err)
	}
}

func TestSignOutFailsWhenRevocationNotWritten(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	c := h.queueLogin()
	h.emailDown.Store(true)
	r := h.signOutCall(c)
	if r.Code != http.StatusServiceUnavailable || !strings.Contains(r.Body, "signout_not_finished") {
		t.Fatalf("sign out with the write failing = %d %s, want 503 signout_not_finished", r.Code, r.Body)
	}
	if h.rev.count() != 0 {
		t.Fatal("a revocation row exists though the write failed")
	}
}

func pendingCookie(r resp) *http.Cookie {
	for _, c := range r.Cookies {
		if c.Name == session.PendingCookieName {
			return c
		}
	}
	return nil
}

func TestFailedSignOutSetsPendingRevocationCookie(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	c := h.queueLogin()
	claims, _ := h.guard.Manager.Parse(c.Value)
	h.emailDown.Store(true)
	r := h.signOutCall(c)
	p := pendingCookie(r)
	if p == nil || !slices.Equal(h.guard.Manager.ParsePending(p.Value), []string{claims.SID}) || !p.HttpOnly || !p.Secure || p.SameSite != http.SameSiteStrictMode || p.Path != "/" || p.MaxAge != session.PendingMaxAge {
		t.Fatalf("pending cookie = %+v", p)
	}
	var cleared bool
	for _, k := range r.Cookies {
		if k.Name == session.CookieName && k.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("the session cookie was not cleared")
	}
	// Even if the browser kept the old session cookie, the pending sid blocks it.
	if rr := h.do(http.MethodGet, "/approve/queue", nil, map[string]string{"Cookie": c.Name + "=" + c.Value + "; " + p.Name + "=" + p.Value}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("a session with a pending sign-out = %d", rr.Code)
	}
}

func TestPendingRevocationRetriedOnNextRequest(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	c := h.queueLogin()
	claims, _ := h.guard.Manager.Parse(c.Value)
	h.emailDown.Store(true)
	p := pendingCookie(h.signOutCall(c))

	// While moose-email is down the queue says sign-out is not finished, with Retry.
	r := h.get("/approve/queue", p)
	if r.Code != http.StatusUnauthorized || !strings.Contains(r.Body, "Sign-out not finished") || !strings.Contains(r.Body, `id="signout-retry"`) {
		t.Fatalf("queue with a pending sign-out = %d %s", r.Code, r.Body)
	}
	if pendingCookie(r) != nil {
		t.Fatal("the pending cookie was reissued or dropped while the write still fails")
	}
	// moose-email is back: the next request, whatever it is, writes the row and drops the cookie.
	h.emailDown.Store(false)
	r = h.get("/approve/queue", p)
	if h.rev.count() != 1 {
		t.Fatalf("revocation rows = %d, want 1", h.rev.count())
	}
	if _, ok := h.rev.rows[claims.SID]; !ok {
		t.Fatal("the row is not for the pending sid")
	}
	dropped := false
	for _, k := range r.Cookies {
		if k.Name == session.PendingCookieName && k.MaxAge < 0 {
			dropped = true
		}
	}
	if !dropped {
		t.Fatalf("the pending cookie was not dropped after the write succeeded: %v", r.Header.Values("Set-Cookie"))
	}
	if strings.Contains(r.Body, "Sign-out not finished") {
		// The page was rendered after the retry succeeded, so it is a plain sign-in.
		t.Fatalf("still shows not finished after the write succeeded: %d %s", r.Code, r.Body)
	}
}

func TestSignedInQueueOffersSignOut(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	r := h.get("/approve/queue", h.queueLogin())
	if !strings.Contains(r.Body, `id="signout"`) || !strings.Contains(r.Body, "/approve/queue/signout") {
		t.Fatalf("the queue has no Sign out: %s", r.Body)
	}
}

func TestSignOutNeedsSameOrigin(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	c := h.queueLogin()
	r := h.do(http.MethodPost, "/approve/queue/signout", nil, map[string]string{"Cookie": c.Name + "=" + c.Value, "Origin": "https://evil.example"})
	if r.Code != http.StatusForbidden {
		t.Fatalf("cross-origin sign out = %d", r.Code)
	}
	if r := h.get("/approve/queue", c); r.Code != http.StatusOK {
		t.Fatalf("a refused sign out ended the session: %d", r.Code)
	}
}

// legacyQueueCookie builds a moose_approver_queue value exactly as the
// pre-workspace approver minted it: owner|exp, signed with service_hmac.
func (h *harness) legacyQueueCookie() *http.Cookie {
	exp := h.clock().Add(10 * time.Minute)
	payload := base64.RawURLEncoding.EncodeToString([]byte(owner + "|" + strconv.FormatInt(exp.Unix(), 10)))
	m := hmac.New(sha256.New, h.secret)
	m.Write([]byte("queue-session\n" + payload))
	return &http.Cookie{Name: session.LegacyQueueCookie, Value: payload + "." + hex.EncodeToString(m.Sum(nil))}
}

func TestLegacyCookiesRejected(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.create(sendBody(work, sendOpts{}))
	legacy := h.legacyQueueCookie()
	r := h.get("/approve/queue", legacy, &http.Cookie{Name: session.LegacyDashboardCookie, Value: "mds_live"})
	if r.Code != http.StatusUnauthorized || strings.Contains(r.Body, "/approve/r/apr_") {
		t.Fatalf("a legacy cookie opened the queue: %d", r.Code)
	}
	// Signing in replaces it with the workspace cookie, and sign out expires both legacy names.
	c := h.queueLogin()
	r = h.signOutCall(c, legacy)
	expired := map[string]bool{}
	for _, k := range r.Cookies {
		if k.MaxAge < 0 {
			expired[k.Name] = true
		}
	}
	for _, n := range []string{session.CookieName, session.LegacyQueueCookie, session.LegacyDashboardCookie} {
		if !expired[n] {
			t.Errorf("sign out did not expire %s", n)
		}
	}
}
