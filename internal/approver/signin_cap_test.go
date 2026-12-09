package approver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/store"
)

func signInBody(client, key string) api.CreateBody {
	p, _ := json.Marshal(api.DashboardSessionPayload{Owner: owner, ClientID: client, ClientName: "App", RedirectURIHost: "app.example", TxnHash: sum(key)})
	return api.CreateBody{IdempotencyKey: key, Kind: api.KindDashboardSession, Payload: p}
}

func tooMany(err error) bool {
	var ae *api.Error
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests && ae.Code == "too_many_sign_ins"
}

// Sign-in approvals are created before anyone signs in, so the API caps how
// many can be open per application and in total. A replay of an open one is
// still answered, a decided or expired one frees its slot, and other kinds
// are not capped.
func TestOpenSignInsAreCappedPerClientAndInTotal(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var first api.CreateResponse
	for i := range store.MaxOpenSignInsPerClient {
		r, _, err := h.client.Create(ctx, signInBody("a", fmt.Sprint("a", i)))
		if err != nil {
			t.Fatalf("sign-in %d: %v", i, err)
		}
		if i == 0 {
			first = r
		}
	}
	if _, _, err := h.client.Create(ctx, signInBody("a", "a-over")); !tooMany(err) {
		t.Fatalf("past the per-client cap: %v, want 429 too_many_sign_ins", err)
	}
	if r, created, err := h.client.Create(ctx, signInBody("a", "a0")); err != nil || created || r.RequestID != first.RequestID {
		t.Fatalf("replay at the cap = %v %v %v, want the open request back", r.RequestID, created, err)
	}
	// Other applications fill the total.
	for i := store.MaxOpenSignInsPerClient; i < store.MaxOpenSignIns; i++ {
		client := fmt.Sprint("c", i/store.MaxOpenSignInsPerClient)
		if _, _, err := h.client.Create(ctx, signInBody(client, fmt.Sprint("t", i))); err != nil {
			t.Fatalf("sign-in %d for %s: %v", i, client, err)
		}
	}
	if _, _, err := h.client.Create(ctx, signInBody("fresh", "fresh-1")); !tooMany(err) {
		t.Fatalf("past the total cap: %v, want 429", err)
	}
	// A send is not a sign-in and is not capped.
	h.create(sendBody(work, sendOpts{Draft: "d1"}))
	// They lapse with the request lifetime, and the slots come back.
	h.advance(store.RequestLifetime + 1)
	if _, _, err := h.client.Create(ctx, signInBody("fresh", "fresh-2")); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}

// Pending sign-ins never reach the owner's workspace queue or history.
func TestSignInsStayOutOfTheWorkspace(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	r := h.create(signInBody("a", "ws"))
	cookie := h.queueLogin()
	for _, path := range []string{"/approve/queue/api/queue", "/approve/queue/api/history"} {
		got := h.get(path, cookie)
		if got.Code != http.StatusOK {
			t.Fatalf("%s = %d", path, got.Code)
		}
		if strings.Contains(got.Body, r.RequestID) {
			t.Errorf("%s lists the sign-in %s", path, r.RequestID)
		}
	}
	h.advance(store.RequestLifetime + 1)
	if got := h.get("/approve/queue/api/history", cookie); strings.Contains(got.Body, r.RequestID) {
		t.Error("an expired sign-in shows in history")
	}
}
