package approver_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/approver/api"
)

// A sign-in approved on its approval page goes back to the sign-in server's
// continue page in the same tab instead of asking the owner to close it.
func TestFallbackApprovalPageForwardsSameTabToContinue(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	dash, _ := json.Marshal(api.DashboardSessionPayload{Owner: owner, ClientID: "client-1", ClientName: "Claude", RedirectURIHost: "claude.ai", TxnHash: sum("x")})
	ds := h.create(api.CreateBody{IdempotencyKey: "dash-continue", Kind: api.KindDashboardSession, Payload: dash})

	page := h.get("/approve/r/" + ds.RequestID + "?continue=/authorize/continue").Body
	if !strings.Contains(page, `data-continue="/authorize/continue"`) {
		t.Fatalf("pending sign-in page does not carry the continue path:\n%s", page)
	}
	if !strings.Contains(page, "location.replace(cont)") {
		t.Fatal("the page script does not forward to the continue path after approval")
	}
	if p := h.get("/approve/r/" + ds.RequestID + "?continue=https://evil.example/x").Body; strings.Contains(p, "data-continue") {
		t.Fatal("a continue value outside the allowlist reached the page")
	}

	if r := h.decide(ds.RequestID, "approve"); r.Code != 200 {
		t.Fatalf("approve: %d %s", r.Code, r.Body)
	}
	done := h.get("/approve/r/" + ds.RequestID + "?continue=/authorize/continue").Body
	if !strings.Contains(done, `data-continue="/authorize/continue"`) || !strings.Contains(done, "Continuing the sign-in") {
		t.Fatalf("approved sign-in page does not forward on:\n%s", done)
	}
}

// Only sign-in requests forward; a send approval ignores ?continue=.
func TestContinueIsIgnoredOutsideSignIn(t *testing.T) {
	h := newHarness(t)
	id := h.create(enableBody(work, "en-continue")).RequestID
	if p := h.get("/approve/r/" + id + "?continue=/authorize/continue").Body; strings.Contains(p, "data-continue") {
		t.Fatal("a non sign-in request carried a continue path")
	}
}

// A sign-in denied on its approval page shows the denial and never forwards to
// the continue page, even when ?continue= is allowlisted.
func TestDeniedFallbackDoesNotForwardIntoASession(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	dash, _ := json.Marshal(api.DashboardSessionPayload{Owner: owner, ClientID: "client-1", ClientName: "Claude", RedirectURIHost: "claude.ai", TxnHash: sum("y")})
	ds := h.create(api.CreateBody{IdempotencyKey: "dash-deny", Kind: api.KindDashboardSession, Payload: dash})
	if r := h.decide(ds.RequestID, "deny"); r.Code != 200 {
		t.Fatalf("deny: %d %s", r.Code, r.Body)
	}
	page := h.get("/approve/r/" + ds.RequestID + "?continue=/authorize/continue").Body
	if strings.Contains(page, "data-continue") || strings.Contains(page, "Continuing the sign-in") {
		t.Fatalf("a denied sign-in forwards to the continue page:\n%s", page)
	}
	if !strings.Contains(page, "Sign-in denied") || !strings.Contains(page, "No session was created") {
		t.Fatalf("a denied sign-in does not say so:\n%s", page)
	}
}
