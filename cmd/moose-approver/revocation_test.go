package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	emailsqlite "github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/workspace/session"
)

// signedInQueue asks for the queue with a fresh workspace session and returns
// the status and the sid the session carries.
func signedInQueue(t *testing.T, w *wiring) (int, string) {
	t.Helper()
	m, err := session.NewManager(w.secret)
	if err != nil {
		t.Fatal(err)
	}
	c, value, err := m.Mint(w.cfg.Owner)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://moose.example.org/approve/queue/api/version", nil)
	r.Header.Set("Origin", "https://moose.example.org")
	r.Header.Set("X-CSRF-Token", "tok")
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: value})
	r.AddCookie(&http.Cookie{Name: session.CSRFCookieName, Value: "tok"})
	rec := httptest.NewRecorder()
	w.handler().ServeHTTP(rec, r)
	return rec.Code, c.SID
}

// With a revocation reader wired, a queue poll checks revocation with that one
// read and never calls moose-email: the Remote client would dial
// moose.example.org, which this test cannot reach.
func TestQueuePollChecksRevocationWithADirectRead(t *testing.T) {
	w := newWiring(t)
	var asked []string
	revoked := false
	var readErr error
	w.revoked = func(_ context.Context, sid string) (bool, error) {
		asked = append(asked, sid)
		return revoked, readErr
	}

	code, sid := signedInQueue(t, w)
	if code != http.StatusOK {
		t.Fatalf("live session: status %d, want 200", code)
	}
	if len(asked) != 1 || asked[0] != sid {
		t.Fatalf("revocation reads %v, want exactly one for %s", asked, sid)
	}

	revoked = true
	if code, _ := signedInQueue(t, w); code != http.StatusUnauthorized {
		t.Fatalf("revoked session: status %d, want 401", code)
	}

	revoked, readErr = false, errors.New("dynamodb unavailable")
	if code, _ := signedInQueue(t, w); code != http.StatusUnauthorized {
		t.Fatalf("failed read: status %d, want 401", code)
	}
}

// The approver reads the row at the key moose-email writes it to.
func TestRevocationReaderFindsTheRowMooseEmailWrites(t *testing.T) {
	ctx := context.Background()
	b, err := emailsqlite.Open(ctx, filepath.Join(t.TempDir(), "email.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	const sid, other = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	if err := estore.New(b).RevokeWorkspaceSession(ctx, sid, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	read := revocationReader(b)
	if rev, err := read(ctx, sid); err != nil || !rev {
		t.Fatalf("revoked sid: %v, %v; want true", rev, err)
	}
	if rev, err := read(ctx, other); err != nil || rev {
		t.Fatalf("live sid: %v, %v; want false", rev, err)
	}
}
