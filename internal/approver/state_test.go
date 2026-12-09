package approver_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func (h *harness) wantState(path, want string) resp {
	h.t.Helper()
	r := h.get(path)
	if r.Code != http.StatusOK || strings.TrimSpace(r.Body) != `{"state":"`+want+`"}` {
		h.t.Fatalf("GET %s = %d %s, want state %s", path, r.Code, r.Body, want)
	}
	if got := r.Header.Get("Cache-Control"); got != "no-store" {
		h.t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	return r
}

func TestStateFollowsApproveAndConsume(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	created := h.create(sendBody(work, sendOpts{}))
	path := "/approve/r/" + created.RequestID + "/state"

	r := h.wantState(path, "pending")
	if strings.Contains(r.Body, "Bob") || strings.Contains(r.Body, "alice@") {
		t.Fatalf("state leaked request content: %s", r.Body)
	}
	h.approveSend(created.RequestID)
	h.wantState(path, "approved")
	if _, err := h.client.Consume(context.Background(), created.RequestID, "claimant"); err != nil {
		t.Fatal(err)
	}
	h.wantState(path, "consumed")
}

func TestStateReportsDeniedAndExpired(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	denied := h.create(enableBody(work, "k-deny"))
	if r := h.decide(denied.RequestID, "deny"); r.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", r.Code, r.Body)
	}
	h.wantState("/approve/r/"+denied.RequestID+"/state", "denied")

	expiring := h.create(enableBody(personal, "k-expire"))
	h.advance(24 * time.Hour)
	h.wantState("/approve/r/"+expiring.RequestID+"/state", "expired")
}

func TestStateUnknownIDIs404JSON(t *testing.T) {
	h := newHarness(t)
	r := h.get("/approve/r/req_nope/state")
	if r.Code != http.StatusNotFound || !strings.Contains(r.Body, `"error":"not_found"`) {
		t.Fatalf("unknown id = %d %s", r.Code, r.Body)
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
}

func TestStateLongPollReturnsOnChange(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	created := h.create(sendBody(work, sendOpts{}))
	path := "/approve/r/" + created.RequestID + "/state?wait=20"

	done := make(chan resp, 1)
	start := time.Now()
	go func() { done <- h.get(path) }()
	time.Sleep(50 * time.Millisecond)
	select {
	case r := <-done:
		t.Fatalf("long poll returned while pending: %d %s", r.Code, r.Body)
	default:
	}
	h.approveSend(created.RequestID)
	select {
	case r := <-done:
		if r.Code != http.StatusOK || strings.TrimSpace(r.Body) != `{"state":"approved"}` {
			t.Fatalf("long poll = %d %s", r.Code, r.Body)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Fatalf("long poll took %s after the change", el)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("long poll did not return after approval")
	}
}

func TestStateRejectsBadWait(t *testing.T) {
	h := newHarness(t)
	created := h.create(sendBody(work, sendOpts{}))
	if r := h.get("/approve/r/" + created.RequestID + "/state?wait=abc"); r.Code != http.StatusBadRequest {
		t.Fatalf("bad wait = %d %s", r.Code, r.Body)
	}
}

func TestTerminalPagesLeadBackToTheQueue(t *testing.T) {
	h := newHarness(t)
	const back = `<a href="/approve/queue">Back to approvals</a>`
	if r := h.get("/approve/r/apr_missing"); r.Code != http.StatusNotFound || !strings.Contains(r.Body, back) {
		t.Errorf("not found page: %d, way back missing", r.Code)
	}
	created := h.create(sendBody(work, sendOpts{}))
	if r := h.get("/approve/r/" + created.RequestID); strings.Contains(r.Body, back) {
		t.Error("a pending request shows the way back instead of its decision")
	}
}
