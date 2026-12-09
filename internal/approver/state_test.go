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

// TestStateAnswersAtOnceWithRetryAfter pins the no-hold contract: a pending
// request answers without waiting, even when an older watcher asks for
// ?wait=60, and tells the watcher when to ask again.
func TestStateAnswersAtOnceWithRetryAfter(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	created := h.create(sendBody(work, sendOpts{}))
	path := "/approve/r/" + created.RequestID + "/state"

	for _, q := range []string{"", "?wait=60", "?wait=abc"} {
		start := time.Now()
		r := h.wantState(path+q, "pending")
		if el := time.Since(start); el > time.Second {
			t.Fatalf("GET %s%s held for %s", path, q, el)
		}
		if got := r.Header.Get("Retry-After"); got != "5" {
			t.Fatalf("GET %s%s Retry-After = %q, want 5", path, q, got)
		}
	}
	h.approveSend(created.RequestID)
	if r := h.wantState(path, "approved"); r.Header.Get("Retry-After") != "" {
		t.Fatalf("terminal state sent Retry-After %q", r.Header.Get("Retry-After"))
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
