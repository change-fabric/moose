// Package session is the shared workspace session: one signed cookie,
// moose_ws at Path=/, that both moose-email and moose-approver accept after a
// passkey sign-in. The cookie is stateless (an HMAC over owner, session id and
// two times); signing out is a revocation row, WSREV#sid in the moose-email
// table, which both Lambdas check on every authenticated request. If that check
// cannot be answered the request is treated as signed out (fail closed).
//
// The package knows no provider: it carries an owner and a session id.
package session

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cookie names and lifetimes.
const (
	// CookieName is the workspace session cookie.
	CookieName = "moose_ws"
	// PendingCookieName holds the sid of a sign-out whose revocation row was not
	// written yet. HttpOnly, Strict, Path=/, ten minutes.
	PendingCookieName = "moose_ws_revoke"
	// PendingMaxAge is the pending-revocation cookie's lifetime in seconds.
	PendingMaxAge = 600
	// CSRFCookieName is the double-submit token cookie shared with the JSON APIs.
	CSRFCookieName = "moose_csrf"
	// LegacyDashboardCookie and LegacyQueueCookie are the pre-workspace cookies.
	// They are never accepted; sign-out only clears them.
	LegacyDashboardCookie = "moose_session"
	LegacyQueueCookie     = "moose_approver_queue"

	// IdleTTL slides on use; AbsoluteTTL never does.
	IdleTTL     = time.Hour
	AbsoluteTTL = 12 * time.Hour

	version = "v1"
	keyInfo = "moose-workspace-session-v1"
)

// Errors returned by Parse and Guard.Authenticate.
var (
	ErrNoSession = errors.New("session: no workspace session")
	ErrInvalid   = errors.New("session: invalid workspace session")
	ErrExpired   = errors.New("session: workspace session expired")
	ErrRevoked   = errors.New("session: workspace session was signed out")
	// ErrUnreachable means the revocation check could not be answered. Callers
	// must treat it as signed out.
	ErrUnreachable = errors.New("session: revocation check unavailable")
)

// Claims is what a valid cookie carries.
type Claims struct {
	Owner string
	// SID is a random 128-bit id, hex encoded.
	SID string
	// IssuedAt is when the session began; the absolute limit counts from it.
	IssuedAt time.Time
	// Expires is the current idle deadline; it slides.
	Expires time.Time
}

// AbsoluteExpiry is when the session ends no matter how often it is used.
func (c Claims) AbsoluteExpiry() time.Time { return c.IssuedAt.Add(AbsoluteTTL) }

// Manager mints, parses and renews session cookie values.
type Manager struct {
	key []byte
	// Now defaults to time.Now.
	Now func() time.Time
}

// NewManager derives the signing key from the shared service_hmac secret with a
// domain separator, so the same secret signs nothing else the same way.
func NewManager(serviceHMAC []byte) (*Manager, error) {
	if len(serviceHMAC) < 32 {
		return nil, errors.New("session: the service HMAC secret must be at least 32 bytes")
	}
	m := hmac.New(sha256.New, serviceHMAC)
	m.Write([]byte(keyInfo))
	return &Manager{key: m.Sum(nil)}, nil
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) mac(payload string) string {
	h := hmac.New(sha256.New, m.key)
	h.Write([]byte(payload))
	return hex.EncodeToString(h.Sum(nil))
}

func (m *Manager) encode(c Claims) string {
	raw := strings.Join([]string{version, c.Owner, c.SID,
		strconv.FormatInt(c.IssuedAt.Unix(), 10), strconv.FormatInt(c.Expires.Unix(), 10)}, "|")
	p := base64.RawURLEncoding.EncodeToString([]byte(raw))
	return p + "." + m.mac(p)
}

// ValidSID reports whether s looks like a session id (32 hex digits).
func ValidSID(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Mint starts a session for owner and returns its claims and cookie value.
func (m *Manager) Mint(owner string) (Claims, string, error) {
	if owner == "" || strings.Contains(owner, "|") {
		return Claims{}, "", fmt.Errorf("session: owner %q cannot be carried in a session", owner)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Claims{}, "", err
	}
	now := m.now().UTC().Truncate(time.Second)
	c := Claims{Owner: owner, SID: hex.EncodeToString(b[:]), IssuedAt: now, Expires: now.Add(IdleTTL)}
	return c, m.encode(c), nil
}

// Parse verifies a cookie value and its lifetimes. It does not check revocation.
func (m *Manager) Parse(value string) (Claims, error) {
	p, mac, ok := strings.Cut(value, ".")
	if !ok || subtle.ConstantTimeCompare([]byte(mac), []byte(m.mac(p))) != 1 {
		return Claims{}, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return Claims{}, ErrInvalid
	}
	f := strings.Split(string(raw), "|")
	if len(f) != 5 || f[0] != version || f[1] == "" || !ValidSID(f[2]) {
		return Claims{}, ErrInvalid
	}
	iat, err1 := strconv.ParseInt(f[3], 10, 64)
	exp, err2 := strconv.ParseInt(f[4], 10, 64)
	if err1 != nil || err2 != nil {
		return Claims{}, ErrInvalid
	}
	c := Claims{Owner: f[1], SID: f[2], IssuedAt: time.Unix(iat, 0).UTC(), Expires: time.Unix(exp, 0).UTC()}
	now := m.now()
	if !now.Before(c.Expires) || !now.Before(c.AbsoluteExpiry()) {
		return c, ErrExpired
	}
	return c, nil
}

// Renew returns a reissued cookie value when more than half the idle window has
// passed since the last issue, with the idle deadline moved to now + IdleTTL but
// never past the absolute limit. ok is false when no reissue is due.
func (m *Manager) Renew(c Claims) (value string, ok bool) {
	now := m.now().UTC().Truncate(time.Second)
	if c.Expires.Sub(now) > IdleTTL/2 {
		return "", false
	}
	next := now.Add(IdleTTL)
	if abs := c.AbsoluteExpiry(); next.After(abs) {
		next = abs
	}
	if !next.After(c.Expires) {
		return "", false
	}
	c.Expires = next
	return m.encode(c), true
}
