package session

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// Revocations is the revocation record the session is checked against. The
// moose-email Lambda reads its own table; the approver reads it through the
// HMAC API (Remote). Revoked must be strongly consistent.
type Revocations interface {
	Revoked(ctx context.Context, sid string) (bool, error)
	// Revoke writes the row; until is when it may be dropped.
	Revoke(ctx context.Context, sid string, until time.Time) error
}

// ErrSignOutNotFinished means the revocation row could not be written. The sid
// is kept in the pending-revocation cookie and the request is retried later.
var ErrSignOutNotFinished = errors.New("session: sign-out not finished")

// Guard authenticates requests against the workspace session.
type Guard struct {
	Manager     *Manager
	Revocations Revocations
	// Insecure drops the Secure cookie flag, for http://localhost in dev.
	Insecure bool
	Log      *slog.Logger
}

func (g *Guard) log() *slog.Logger {
	if g.Log != nil {
		return g.Log
	}
	return slog.Default()
}

func (g *Guard) now() time.Time { return g.Manager.now() }

func (g *Guard) cookie(name, value, path string, maxAge int, sameSite http.SameSite) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge, HttpOnly: true,
		Secure: !g.Insecure, SameSite: sameSite}
}

// SessionCookie is the cookie for a session value. It is Lax because the OAuth
// return from a provider is a top-level GET.
func (g *Guard) SessionCookie(value string) *http.Cookie {
	return g.cookie(CookieName, value, "/", int(AbsoluteTTL/time.Second), http.SameSiteLaxMode)
}

// ErrTooManyPending refuses a sign-in while the pending-revocation cookie is
// full, so a later failed sign-out never has to drop an unrevoked sid.
var ErrTooManyPending = errors.New("session: too many unfinished sign-outs; retry sign-out first")

// Start mints a session for owner and sets its cookie. r may be nil.
func (g *Guard) Start(w http.ResponseWriter, r *http.Request, owner string) (Claims, error) {
	if r != nil && len(g.pendingSIDs(r)) >= MaxPendingSIDs-1 {
		return Claims{}, ErrTooManyPending
	}
	c, v, err := g.Manager.Mint(owner)
	if err != nil {
		return Claims{}, err
	}
	http.SetCookie(w, g.SessionCookie(v))
	return c, nil
}

// MaxPendingSIDs caps how many unfinished sign-outs the pending cookie holds.
const MaxPendingSIDs = 4

// pendingSIDs is the verified sid list of the pending-revocation cookie. The
// cookie is HMAC-signed by Manager, so a value moose did not set is ignored and
// cannot make either Lambda write a revocation row.
func (g *Guard) pendingSIDs(r *http.Request) []string {
	c, err := r.Cookie(PendingCookieName)
	if err != nil || g == nil || g.Manager == nil {
		return nil
	}
	return g.Manager.ParsePending(c.Value)
}

func (g *Guard) setPending(w http.ResponseWriter, sids []string) {
	http.SetCookie(w, g.cookie(PendingCookieName, g.Manager.EncodePending(sids), "/", PendingMaxAge, http.SameSiteStrictMode))
}

func (g *Guard) clearPending(w http.ResponseWriter) {
	http.SetCookie(w, g.cookie(PendingCookieName, "", "/", -1, http.SameSiteStrictMode))
}

// Authenticate returns the live session of r. Every call checks the revocation
// row; a check that errors yields ErrUnreachable and the caller must answer 401.
// A session that is more than half through its idle window is reissued on w.
func (g *Guard) Authenticate(w http.ResponseWriter, r *http.Request) (Claims, error) {
	ck, err := r.Cookie(CookieName)
	if err != nil || ck.Value == "" {
		return Claims{}, ErrNoSession
	}
	c, err := g.Manager.Parse(ck.Value)
	if err != nil {
		return Claims{}, err
	}
	for _, sid := range g.pendingSIDs(r) {
		if sid == c.SID {
			return Claims{}, ErrRevoked
		}
	}
	if g.Revocations == nil {
		return Claims{}, fmt.Errorf("%w: no revocation store", ErrUnreachable)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	revoked, err := g.Revocations.Revoked(ctx, c.SID)
	if err != nil {
		g.log().Warn("workspace session: revocation check failed; treating as signed out", "err", err)
		return Claims{}, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if revoked {
		return Claims{}, ErrRevoked
	}
	if v, ok := g.Manager.Renew(c); ok && w != nil {
		http.SetCookie(w, g.SessionCookie(v))
	}
	return c, nil
}

// Middleware retries a pending revocation before the request is served. It runs
// on every request that carries moose_ws_revoke, whichever Lambda gets it, and
// drops the cookie once the write succeeds.
func (g *Guard) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sids := g.pendingSIDs(r); len(sids) > 0 && g.Revocations != nil {
			var left []string
			for _, sid := range sids {
				ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
				err := g.Revocations.Revoke(ctx, sid, g.now().Add(AbsoluteTTL))
				cancel()
				if err != nil {
					g.log().Warn("workspace session: pending revocation retry failed", "err", err)
					left = append(left, sid)
				}
			}
			switch {
			case len(left) == 0:
				g.clearPending(w)
				r = withoutCookie(r, PendingCookieName) // the handler sees a finished sign-out
			case len(left) < len(sids):
				g.setPending(w, left)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// PendingSignOut reports whether r carries a valid unfinished sign-out, for
// the "Sign-out not finished" notice.
func (g *Guard) PendingSignOut(r *http.Request) bool { return len(g.pendingSIDs(r)) > 0 }

// ClearCookies appends Set-Cookie headers that end the session and remove the
// legacy cookies. The CSRF cookie goes too, at both of its paths.
func (g *Guard) ClearCookies(w http.ResponseWriter) {
	http.SetCookie(w, g.cookie(CookieName, "", "/", -1, http.SameSiteLaxMode))
	http.SetCookie(w, g.cookie(PendingCookieName, "", "/", -1, http.SameSiteStrictMode))
	http.SetCookie(w, g.cookie(LegacyDashboardCookie, "", "/connect/", -1, http.SameSiteLaxMode))
	http.SetCookie(w, g.cookie(LegacyQueueCookie, "", "/approve", -1, http.SameSiteStrictMode))
	http.SetCookie(w, g.cookie(CSRFCookieName, "", "/connect/", -1, http.SameSiteStrictMode))
	http.SetCookie(w, g.cookie(CSRFCookieName, "", "/", -1, http.SameSiteStrictMode))
}

// SignOut revokes the session of r. It succeeds only once the revocation row is
// written. On a failed write it keeps the sid in the pending-revocation cookie,
// clears the session cookie, and returns ErrSignOutNotFinished, so the session
// is dead locally and the write is retried on the next request.
func (g *Guard) SignOut(w http.ResponseWriter, r *http.Request) error {
	type rev struct {
		sid   string
		until time.Time
	}
	var todo []rev
	if ck, err := r.Cookie(CookieName); err == nil {
		// An idle-expired cookie is still revoked: a copy elsewhere may have
		// kept renewing it. Only a cookie past its absolute limit is dead
		// everywhere. A tampered one cannot be read.
		c, err := g.Manager.Parse(ck.Value)
		if err == nil || (errors.Is(err, ErrExpired) && g.now().Before(c.AbsoluteExpiry())) {
			todo = append(todo, rev{c.SID, c.AbsoluteExpiry()})
		}
	}
	for _, sid := range g.pendingSIDs(r) {
		if len(todo) == 0 || todo[0].sid != sid {
			todo = append(todo, rev{sid, g.now().Add(AbsoluteTTL)})
		}
	}
	var failed []string
	for _, t := range todo {
		if g.Revocations == nil {
			failed = append(failed, t.sid)
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		err := g.Revocations.Revoke(ctx, t.sid, t.until)
		cancel()
		if err != nil {
			g.log().Warn("workspace session: sign-out revocation not written", "err", err)
			failed = append(failed, t.sid)
		}
	}
	if len(failed) > 0 {
		http.SetCookie(w, g.cookie(CookieName, "", "/", -1, http.SameSiteLaxMode))
		g.setPending(w, failed)
		return ErrSignOutNotFinished
	}
	g.ClearCookies(w)
	return nil
}

// ErrCSRF is returned by CheckJSONCSRF.
var ErrCSRF = errors.New("session: csrf check failed")

// CheckJSONCSRF is the check for JSON APIs: the X-CSRF-Token header must equal
// the moose_csrf cookie, Origin must equal origin, and Sec-Fetch-Site must be
// same-origin. All three must be present. Safe methods are not checked.
func CheckJSONCSRF(r *http.Request, origin string) error {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	if r.Header.Get("Origin") != origin || origin == "" {
		return fmt.Errorf("%w: origin", ErrCSRF)
	}
	if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		return fmt.Errorf("%w: sec-fetch-site", ErrCSRF)
	}
	c, err := r.Cookie(CSRFCookieName)
	h := r.Header.Get("X-CSRF-Token")
	if err != nil || c.Value == "" || h == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(h)) != 1 {
		return fmt.Errorf("%w: token", ErrCSRF)
	}
	return nil
}

// withoutCookie returns r with the named cookie removed from its Cookie header.
func withoutCookie(r *http.Request, name string) *http.Request {
	cs := r.Cookies()
	r2 := r.Clone(r.Context())
	r2.Header.Del("Cookie")
	for _, c := range cs {
		if c.Name != name {
			r2.AddCookie(c)
		}
	}
	return r2
}
