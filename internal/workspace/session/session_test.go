package session_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/workspace/session"
)

var secret = []byte(strings.Repeat("service-hmac-", 4))

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newManager(t *testing.T) (*session.Manager, *clock) {
	t.Helper()
	m, err := session.NewManager(secret)
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)}
	m.Now = c.now
	return m, c
}

func TestSessionRoundTrip(t *testing.T) {
	m, c := newManager(t)
	claims, value, err := m.Mint("owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Parse(value)
	if err != nil {
		t.Fatal(err)
	}
	if got.Owner != "owner@example.com" || got.SID != claims.SID || !session.ValidSID(got.SID) ||
		!got.IssuedAt.Equal(c.t) || !got.Expires.Equal(c.t.Add(session.IdleTTL)) {
		t.Fatalf("claims = %+v", got)
	}
	_, other, _ := m.Mint("owner@example.com")
	if other == value {
		t.Fatal("two sessions share a value")
	}
	if _, _, err := m.Mint("a|b"); err == nil {
		t.Fatal("an owner containing the field separator was accepted")
	}
	if _, err := session.NewManager([]byte("short")); err == nil {
		t.Fatal("a short service secret was accepted")
	}
}

func TestSessionKeyIsDomainSeparated(t *testing.T) {
	m, _ := newManager(t)
	_, value, _ := m.Mint("owner")
	// The same secret used raw (as the approver API does) must not verify.
	p, _, _ := strings.Cut(value, ".")
	forged := p + "." + rawMAC(p)
	if _, err := m.Parse(forged); !errors.Is(err, session.ErrInvalid) {
		t.Fatalf("a MAC under the raw service secret verified: %v", err)
	}
}

func TestSessionRejectsTamper(t *testing.T) {
	m, _ := newManager(t)
	_, value, _ := m.Mint("owner")
	p, mac, _ := strings.Cut(value, ".")
	for name, v := range map[string]string{
		"empty":        "",
		"no mac":       p,
		"flipped mac":  p + "." + flip(mac),
		"flipped body": flip(p) + "." + mac,
		"garbage":      "x.y",
	} {
		if _, err := m.Parse(v); !errors.Is(err, session.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	// A different secret does not verify.
	other, _ := session.NewManager([]byte(strings.Repeat("another-secret-", 4)))
	if _, err := other.Parse(value); !errors.Is(err, session.ErrInvalid) {
		t.Errorf("another secret: %v", err)
	}
}

func TestSessionSlidingRenewal(t *testing.T) {
	m, c := newManager(t)
	claims, _, _ := m.Mint("owner")
	// Not yet half through the idle window: no reissue.
	c.advance(20 * time.Minute)
	if _, ok := m.Renew(claims); ok {
		t.Fatal("reissued before half the idle window passed")
	}
	// Past half: reissue, idle moves to now + 1 h, session start is kept.
	c.advance(15 * time.Minute)
	v, ok := m.Renew(claims)
	if !ok {
		t.Fatal("no reissue after half the idle window")
	}
	got, err := m.Parse(v)
	if err != nil {
		t.Fatal(err)
	}
	if !got.IssuedAt.Equal(claims.IssuedAt) || !got.Expires.Equal(c.t.Add(session.IdleTTL)) || got.SID != claims.SID {
		t.Fatalf("renewed = %+v", got)
	}
	// Unused for an hour it lapses.
	c.advance(session.IdleTTL + time.Second)
	if _, err := m.Parse(v); !errors.Is(err, session.ErrExpired) {
		t.Fatalf("idle session: %v", err)
	}
}

func TestSessionAbsoluteExpiry(t *testing.T) {
	m, c := newManager(t)
	claims, value, _ := m.Mint("owner")
	// Use it every 40 minutes for 11 h 20 min; it keeps sliding.
	for i := 0; i < 17; i++ {
		c.advance(40 * time.Minute)
		got, err := m.Parse(value)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if v, ok := m.Renew(got); ok {
			value = v
		}
	}
	// The idle deadline never passes the absolute one.
	got, _ := m.Parse(value)
	if got.Expires.After(claims.AbsoluteExpiry()) {
		t.Fatalf("idle deadline %v passes the absolute %v", got.Expires, claims.AbsoluteExpiry())
	}
	// At 12 h the session ends however recently it was used.
	c.t = claims.AbsoluteExpiry().Add(-time.Minute)
	if v, ok := m.Renew(got); ok {
		value = v
	}
	if _, err := m.Parse(value); err != nil {
		t.Fatalf("one minute before the absolute limit: %v", err)
	}
	c.advance(2 * time.Minute)
	if _, err := m.Parse(value); !errors.Is(err, session.ErrExpired) {
		t.Fatalf("after the absolute limit: %v", err)
	}
}

func TestJSONCSRFRequiresHeaderAndOrigin(t *testing.T) {
	const origin = "https://moose.example.org"
	req := func(mut func(*http.Request)) *http.Request {
		r := httptest.NewRequest(http.MethodPost, origin+"/connect/api/accounts", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-CSRF-Token", "tok")
		r.AddCookie(&http.Cookie{Name: session.CSRFCookieName, Value: "tok"})
		if mut != nil {
			mut(r)
		}
		return r
	}
	if err := session.CheckJSONCSRF(req(nil), origin); err != nil {
		t.Fatalf("a good request: %v", err)
	}
	for name, mut := range map[string]func(*http.Request){
		"no header":        func(r *http.Request) { r.Header.Del("X-CSRF-Token") },
		"wrong header":     func(r *http.Request) { r.Header.Set("X-CSRF-Token", "nope") },
		"no cookie":        func(r *http.Request) { r.Header.Set("Cookie", "") },
		"form field only":  func(r *http.Request) { r.Header.Del("X-CSRF-Token"); r.Form = map[string][]string{"csrf": {"tok"}} },
		"no origin":        func(r *http.Request) { r.Header.Del("Origin") },
		"foreign origin":   func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"null origin":      func(r *http.Request) { r.Header.Set("Origin", "null") },
		"no fetch site":    func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") },
		"cross-site fetch": func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"same-site fetch":  func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
	} {
		if err := session.CheckJSONCSRF(req(mut), origin); !errors.Is(err, session.ErrCSRF) {
			t.Errorf("%s: err = %v, want ErrCSRF", name, err)
		}
	}
	get := req(func(r *http.Request) { r.Method = http.MethodGet; r.Header.Del("Origin") })
	if err := session.CheckJSONCSRF(get, origin); err != nil {
		t.Errorf("a GET is not checked: %v", err)
	}
	if err := session.CheckJSONCSRF(req(nil), ""); err == nil {
		t.Error("an unconfigured origin accepted a request")
	}
}

// fakeRevs is an in-memory revocation store.
type fakeRevs struct {
	rows map[string]time.Time
	down bool
}

func (f *fakeRevs) Revoked(_ context.Context, sid string) (bool, error) {
	if f.down {
		return false, errors.New("unreachable")
	}
	_, ok := f.rows[sid]
	return ok, nil
}

func (f *fakeRevs) Revoke(_ context.Context, sid string, until time.Time) error {
	if f.down {
		return errors.New("unreachable")
	}
	f.rows[sid] = until
	return nil
}

func TestGuardFailsClosedWithoutARevocationStore(t *testing.T) {
	m, _ := newManager(t)
	g := &session.Guard{Manager: m}
	_, v, _ := m.Mint("owner")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: v})
	if _, err := g.Authenticate(httptest.NewRecorder(), r); !errors.Is(err, session.ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
}

func TestGuardCookieAttributes(t *testing.T) {
	m, _ := newManager(t)
	g := &session.Guard{Manager: m, Revocations: &fakeRevs{rows: map[string]time.Time{}}}
	w := httptest.NewRecorder()
	if _, err := g.Start(w, nil, "owner"); err != nil {
		t.Fatal(err)
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 {
		t.Fatalf("cookies = %v", cs)
	}
	c := cs[0]
	if c.Name != "moose_ws" || c.Path != "/" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie = %+v", c)
	}
}

func flip(s string) string {
	b := []byte(s)
	if b[0] == 'a' {
		b[0] = 'b'
	} else {
		b[0] = 'a'
	}
	return string(b)
}

func pendingOf(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == session.PendingCookieName {
			return c
		}
	}
	return nil
}

// A cookie past its idle deadline but inside the absolute limit is still
// revoked at sign-out: a copy elsewhere may have kept renewing it.
func TestSignOutRevokesIdleExpiredSession(t *testing.T) {
	m, c := newManager(t)
	revs := &fakeRevs{rows: map[string]time.Time{}}
	g := &session.Guard{Manager: m, Revocations: revs}
	claims, v, _ := m.Mint("owner")
	c.advance(session.IdleTTL + time.Minute)
	r := httptest.NewRequest(http.MethodPost, "/connect/signout", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: v})
	if err := g.SignOut(httptest.NewRecorder(), r); err != nil {
		t.Fatal(err)
	}
	if _, ok := revs.rows[claims.SID]; !ok {
		t.Fatal("an idle-expired session was not revoked at sign-out")
	}
}

// Two failed sign-outs keep both sids, and the list is capped.
func TestPendingCookieKeepsEveryFailedSID(t *testing.T) {
	m, _ := newManager(t)
	revs := &fakeRevs{rows: map[string]time.Time{}, down: true}
	g := &session.Guard{Manager: m, Revocations: revs}
	first, v1, _ := m.Mint("owner")
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: v1})
	w := httptest.NewRecorder()
	if err := g.SignOut(w, r); !errors.Is(err, session.ErrSignOutNotFinished) {
		t.Fatalf("err = %v", err)
	}
	p := pendingOf(t, w)
	second, v2, _ := m.Mint("owner")
	r = httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: v2})
	r.AddCookie(p)
	w = httptest.NewRecorder()
	_ = g.SignOut(w, r)
	got := m.ParsePending(pendingOf(t, w).Value)
	if len(got) != 2 || got[0] != second.SID || got[1] != first.SID {
		t.Fatalf("pending sids = %v, want [%s %s]", got, second.SID, first.SID)
	}
	// After recovery the next request revokes both.
	revs.down = false
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(pendingOf(t, w))
	g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), r)
	if _, ok := revs.rows[first.SID]; !ok {
		t.Error("the first pending sid was not revoked")
	}
	if _, ok := revs.rows[second.SID]; !ok {
		t.Error("the second pending sid was not revoked")
	}
	// The cap.
	many := []string{first.SID, second.SID, first.SID, second.SID, first.SID}
	if n := len(m.ParsePending(m.EncodePending(many))); n != session.MaxPendingSIDs {
		t.Fatalf("encoded %d sids, want the cap %d", n, session.MaxPendingSIDs)
	}
}

// A pending cookie moose did not sign is ignored: no revocation write, no notice.
func TestUnsignedPendingCookieIgnored(t *testing.T) {
	m, _ := newManager(t)
	revs := &fakeRevs{rows: map[string]time.Time{}}
	g := &session.Guard{Manager: m, Revocations: revs}
	sid := strings.Repeat("ab", 16)
	for _, v := range []string{sid, m.EncodePending([]string{sid})[:40] + "." + strings.Repeat("0", 64)} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: session.PendingCookieName, Value: v})
		g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), r)
		if g.PendingSignOut(r) {
			t.Errorf("%q: an unsigned pending cookie shows the notice", v)
		}
	}
	if len(revs.rows) != 0 {
		t.Fatalf("an unsigned pending cookie wrote revocations: %v", revs.rows)
	}
}

// Repeated failed sign-outs never lose a sid: once the pending cookie could
// overflow, sign-in is refused, and after recovery every session is revoked.
func TestRepeatedFailedSignOutsLoseNoSID(t *testing.T) {
	m, _ := newManager(t)
	revs := &fakeRevs{rows: map[string]time.Time{}, down: true}
	g := &session.Guard{Manager: m, Revocations: revs}
	var pending *http.Cookie
	var sids []string
	for i := 0; i < 5; i++ {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		if pending != nil {
			r.AddCookie(pending)
		}
		w := httptest.NewRecorder()
		c, err := g.Start(w, r, "owner")
		if err != nil {
			if !errors.Is(err, session.ErrTooManyPending) || len(sids) != session.MaxPendingSIDs-1 {
				t.Fatalf("sign-in %d: err %v with %d pending", i, err, len(sids))
			}
			break
		}
		sids = append(sids, c.SID)
		r = httptest.NewRequest(http.MethodPost, "/", nil)
		r.AddCookie(w.Result().Cookies()[0])
		if pending != nil {
			r.AddCookie(pending)
		}
		w = httptest.NewRecorder()
		_ = g.SignOut(w, r)
		pending = pendingOf(t, w)
	}
	if got := m.ParsePending(pending.Value); len(got) != len(sids) {
		t.Fatalf("pending holds %d sids, want all %d", len(got), len(sids))
	}
	revs.down = false
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(pending)
	g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), r)
	for _, sid := range sids {
		if _, ok := revs.rows[sid]; !ok {
			t.Errorf("sid %s was never revoked", sid)
		}
	}
}

// A revocation that failed stays retryable for the whole absolute window:
// hours later the pending cookie still revokes the sid, and a copy dies.
func TestPendingRevocationRetryableUntilAbsoluteExpiry(t *testing.T) {
	m, c := newManager(t)
	revs := &fakeRevs{rows: map[string]time.Time{}, down: true}
	g := &session.Guard{Manager: m, Revocations: revs}
	_, v, _ := m.Mint("owner")
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: v})
	w := httptest.NewRecorder()
	if err := g.SignOut(w, r); !errors.Is(err, session.ErrSignOutNotFinished) {
		t.Fatalf("err = %v", err)
	}
	p := pendingOf(t, w)
	if time.Duration(p.MaxAge)*time.Second < session.AbsoluteTTL {
		t.Fatalf("pending cookie lives %ds, less than the %v absolute limit", p.MaxAge, session.AbsoluteTTL)
	}
	revs.down = false
	c.advance(session.IdleTTL / 2) // a copy keeps renewing meanwhile
	c.advance(11 * time.Hour)
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(p)
	g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), r)
	if len(revs.rows) != 1 {
		t.Fatal("the pending revocation was not retried hours later")
	}
}

// The known limit: a failed sign-out with no retry leaves a copied cookie
// accepted (renewing as it goes) until the absolute limit, then refused.
func TestUnretriedSignOutCopyLivesToAbsoluteExpiry(t *testing.T) {
	m, c := newManager(t)
	revs := &fakeRevs{rows: map[string]time.Time{}, down: true}
	g := &session.Guard{Manager: m, Revocations: revs}
	_, v, _ := m.Mint("owner")
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: v})
	_ = g.SignOut(httptest.NewRecorder(), r)
	revs.down = false
	copyValue := v
	for elapsed := time.Duration(0); elapsed < session.AbsoluteTTL-session.IdleTTL; elapsed += session.IdleTTL / 2 {
		c.advance(session.IdleTTL / 2)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: session.CookieName, Value: copyValue})
		w := httptest.NewRecorder()
		if _, err := g.Authenticate(w, req); err != nil {
			t.Fatalf("copy refused after %v: %v", elapsed, err)
		}
		for _, k := range w.Result().Cookies() {
			if k.Name == session.CookieName {
				copyValue = k.Value
			}
		}
	}
	c.advance(session.AbsoluteTTL)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: session.CookieName, Value: copyValue})
	if _, err := g.Authenticate(httptest.NewRecorder(), req); !errors.Is(err, session.ErrExpired) {
		t.Fatalf("copy after the absolute limit: err = %v, want ErrExpired", err)
	}
}
