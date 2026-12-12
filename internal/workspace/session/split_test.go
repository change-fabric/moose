package session

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type recordingRevocations struct {
	revoked []string
	until   time.Time
}

func (r *recordingRevocations) Revoked(context.Context, string) (bool, error) {
	return false, errors.New("Split must not ask the writer whether a session is revoked")
}

func (r *recordingRevocations) Revoke(_ context.Context, sid string, until time.Time) error {
	r.revoked = append(r.revoked, sid)
	r.until = until
	return nil
}

func TestSplitReadsThroughReadAndWritesThroughWrite(t *testing.T) {
	const sid = "0123456789abcdef0123456789abcdef"
	var asked []string
	w := &recordingRevocations{}
	s := Split{Read: func(_ context.Context, got string) (bool, error) { asked = append(asked, got); return true, nil }, Write: w}

	if rev, err := s.Revoked(context.Background(), sid); err != nil || !rev {
		t.Fatalf("Revoked = %v, %v; want true from Read", rev, err)
	}
	if len(asked) != 1 || asked[0] != sid {
		t.Fatalf("Read asked about %v, want [%s]", asked, sid)
	}
	until := time.Unix(1_900_000_000, 0)
	if err := s.Revoke(context.Background(), sid, until); err != nil {
		t.Fatal(err)
	}
	if len(w.revoked) != 1 || w.revoked[0] != sid || !w.until.Equal(until) {
		t.Fatalf("Write got %v until %v", w.revoked, w.until)
	}
}

func TestSplitRefusesAnInvalidSIDWithoutReading(t *testing.T) {
	s := Split{Read: func(context.Context, string) (bool, error) {
		t.Fatal("Read called for an invalid sid")
		return false, nil
	}, Write: &recordingRevocations{}}
	if _, err := s.Revoked(context.Background(), "WSREV#x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestSplitReadErrorSignsTheRequestOut(t *testing.T) {
	m, err := NewManager([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	_, value, err := m.Mint("owner")
	if err != nil {
		t.Fatal(err)
	}
	g := &Guard{Manager: m, Revocations: Split{
		Read:  func(context.Context, string) (bool, error) { return false, errors.New("dynamodb down") },
		Write: &recordingRevocations{},
	}}
	r := httptest.NewRequest(http.MethodGet, "/approve/queue", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: value})
	if _, err := g.Authenticate(nil, r); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Authenticate err = %v, want ErrUnreachable", err)
	}
}
