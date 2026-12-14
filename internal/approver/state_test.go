package approver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/pages"
)

func (h *harness) wantState(path, want string) resp {
	h.t.Helper()
	r := h.get(path)
	var got struct{ State, Execution string }
	if err := json.Unmarshal([]byte(r.Body), &got); err != nil || r.Code != http.StatusOK || got.State != want {
		h.t.Fatalf("GET %s = %d %s, want state %s", path, r.Code, r.Body, want)
	}
	if want == "pending" && strings.Contains(r.Body, "execution") {
		h.t.Fatalf("GET %s reports an execution before approval: %s", path, r.Body)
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
	if r := h.wantState(path, "approved"); !strings.Contains(r.Body, `"execution":"waiting_for_agent"`) {
		t.Fatalf("approved send reports %s", r.Body)
	}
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

// TestStateAnswersAtOnceWithRetryAfter pins the no-hold path: without a
// valid ?wait a pending request answers at once from one read and tells the
// watcher when to ask again.
func TestStateAnswersAtOnceWithRetryAfter(t *testing.T) {
	cb := &countingBackend{}
	h := newHarnessOn(t, func(b estore.Backend) estore.Backend { cb.Backend = b; return cb })
	h.enroll()
	created := h.create(sendBody(work, sendOpts{}))
	path := "/approve/r/" + created.RequestID + "/state"

	for _, q := range []string{"", "?wait=abc", "?wait=-3", "?wait=0"} {
		cb.gets.Store(0)
		start := time.Now()
		r := h.wantState(path+q, "pending")
		if el := time.Since(start); el > time.Second {
			t.Fatalf("GET %s%s held for %s", path, q, el)
		}
		if got := r.Header.Get("Retry-After"); got != strconv.Itoa(pages.StateRetryAfter) {
			t.Fatalf("GET %s%s Retry-After = %q, want 5", path, q, got)
		}
		if g := cb.gets.Load(); g != 1 {
			t.Fatalf("GET %s%s made %d reads, want 1", path, q, g)
		}
	}
	h.approveSend(created.RequestID)
	if r := h.wantState(path, "approved"); r.Header.Get("Retry-After") != "" {
		t.Fatalf("terminal state sent Retry-After %q", r.Header.Get("Retry-After"))
	}
}

// TestStateLegacyWaitHoldsFiveSecondsWithTwoReads bounds an older watcher
// that loops ?wait=20 without sleeping: about one call per 5 s, two reads each.
func TestStateLegacyWaitHoldsFiveSecondsWithTwoReads(t *testing.T) {
	for _, n := range []string{"1", "60"} {
		t.Run("wait="+n, func(t *testing.T) {
			t.Parallel()
			cb := &countingBackend{}
			h := newHarnessOn(t, func(b estore.Backend) estore.Backend { cb.Backend = b; return cb })
			created := h.create(sendBody(work, sendOpts{}))
			cb.gets.Store(0)
			start := time.Now()
			r := h.wantState("/approve/r/"+created.RequestID+"/state?wait="+n, "pending")
			if el := time.Since(start); el < 4500*time.Millisecond || el > 6*time.Second {
				t.Fatalf("wait=%s returned after %s, want about 5s", n, el)
			}
			if g := cb.gets.Load(); g != 2 {
				t.Fatalf("wait=%s made %d reads, want 2", n, g)
			}
			if r.Header.Get("Retry-After") != strconv.Itoa(pages.StateRetryAfter) {
				t.Fatalf("Retry-After = %q", r.Header.Get("Retry-After"))
			}
		})
	}
}

// TestStateLegacyWaitSeesADecisionAtTheEnd checks the closing read reports a
// decision made during the hold.
func TestStateLegacyWaitSeesADecisionAtTheEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.enroll()
	created := h.create(sendBody(work, sendOpts{}))
	done := make(chan resp, 1)
	go func() { done <- h.get("/approve/r/" + created.RequestID + "/state?wait=1") }()
	time.Sleep(100 * time.Millisecond)
	h.approveSend(created.RequestID)
	if r := <-done; strings.TrimSpace(r.Body) != `{"execution":"waiting_for_agent","state":"approved"}` {
		t.Fatalf("wait=1 = %d %s", r.Code, r.Body)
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
