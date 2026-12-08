package approver_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/approver/webauthn"
)

func (h *harness) request(id string) store.Request {
	h.t.Helper()
	r, err := h.st.GetRequest(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func staleItems(h *harness, id string) []store.BoundItem {
	items := h.rendered(id)
	items[0].PayloadSHA256 = strings.Repeat("0", 64)
	return items
}

// One approve begin records the FROM confirmation and stores the challenge
// together (D7): there is no separate tap, and a begin that is refused records
// nothing.
func TestApproveBeginRecordsFromAtomically(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	id := h.create(sendBody(work, sendOpts{})).RequestID
	if h.request(id).FromConfirmedAt != nil {
		t.Fatal("a new request is already FROM-confirmed")
	}
	if r := h.post("/approve/r/"+id+"/from", nil); r.Code != http.StatusNotFound && r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("the separate FROM tap still exists: %d", r.Code)
	}

	// Refused begins record nothing.
	for name, in := range map[string]map[string]any{
		"stale sha":    {"action": "approve", "items": staleItems(h, id), "confirm_from": []string{work.ID}},
		"no confirm":   {"action": "approve", "items": h.rendered(id)},
		"wrong sender": {"action": "approve", "items": h.rendered(id), "confirm_from": []string{personal.ID}},
	} {
		if r := h.postJSON("/approve/r/"+id+"/begin", in); r.Code != http.StatusConflict {
			t.Fatalf("%s: %d %s, want 409", name, r.Code, r.Body)
		}
		if h.request(id).FromConfirmedAt != nil {
			t.Fatalf("%s: a refused begin recorded the FROM confirmation", name)
		}
	}

	// One accepted begin: confirmation recorded, challenge usable.
	body, begin := h.assertionFor(id, "approve")
	if body == nil {
		t.Fatalf("begin: %d %s", begin.Code, begin.Body)
	}
	if h.request(id).FromConfirmedAt == nil {
		t.Fatal("approve begin did not record the FROM confirmation")
	}
	if r := h.post("/approve/r/"+id+"/finish", body); r.Code != http.StatusOK {
		t.Fatalf("finish: %d %s", r.Code, r.Body)
	}
}

// The sender set the client says it showed must be exactly the request's
// sender accounts.
func TestApproveBeginRejectsMismatchedFromSet(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	id := h.create(sendBody(work, sendOpts{})).RequestID
	for name, from := range map[string][]string{
		"another account":   {personal.ID},
		"extra account":     {work.ID, personal.ID},
		"repeated account":  {work.ID, work.ID},
		"empty account id":  {""},
		"matching but case": {strings.ToUpper(work.ID)},
	} {
		in := h.beginBody(id, "approve")
		in["confirm_from"] = from
		r := h.postJSON("/approve/r/"+id+"/begin", in)
		if r.Code != http.StatusConflict || !strings.Contains(r.Body, "from_mismatch") {
			t.Errorf("%s: %d %s, want 409 from_mismatch", name, r.Code, r.Body)
		}
	}
	if h.request(id).FromConfirmedAt != nil {
		t.Fatal("a mismatched set recorded the FROM confirmation")
	}
	// A request with no sender account takes no confirmation.
	dash := h.beginBody(id, "deny")
	dash["confirm_from"] = []string{work.ID}
	if r := h.postJSON("/approve/r/"+id+"/begin", dash); r.Code != http.StatusBadRequest || h.request(id).FromConfirmedAt != nil {
		t.Fatalf("a deny that confirms a sender: %d %s", r.Code, r.Body)
	}
}

// A begin names the payload hash the client rendered. A hash that is not the
// live one is refused with code changed, and nothing is approved or confirmed.
func TestBeginRejectsStalePayloadSha(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	id := h.create(sendBody(work, sendOpts{})).RequestID
	for _, action := range []string{"approve", "deny"} {
		in := h.beginBody(id, action)
		in["items"] = staleItems(h, id)
		r := h.postJSON("/approve/r/"+id+"/begin", in)
		if r.Code != http.StatusConflict || !strings.Contains(r.Body, `"error":"changed"`) || !strings.Contains(r.Body, "This request changed. Review it again.") {
			t.Errorf("%s with a stale sha: %d %s", action, r.Code, r.Body)
		}
	}
	// The request is not what the page showed: another request's hash, an extra
	// item, a repeated item, a wrong id.
	other := h.create(sendBody(work, sendOpts{Draft: "other"})).RequestID
	for name, items := range map[string][]store.BoundItem{
		"another request's hash": {{ID: id, PayloadSHA256: h.request(other).PayloadSHA256}},
		"another request's id":   {{ID: other, PayloadSHA256: h.request(id).PayloadSHA256}},
		"an extra item":          append(h.rendered(id), h.rendered(other)...),
		"an empty hash":          {{ID: id}},
	} {
		in := h.beginBody(id, "approve")
		in["items"] = items
		if r := h.postJSON("/approve/r/"+id+"/begin", in); r.Code != http.StatusConflict || !strings.Contains(r.Body, `"error":"changed"`) {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	// A batch is bound to every message in it.
	batch, items, _ := h.batchOf(work, "one", "two")
	in := h.beginBody(batch.RequestID, "approve")
	rendered := h.rendered(batch.RequestID)
	rendered[2].PayloadSHA256 = items[0].PayloadSHA256
	in["items"] = rendered
	if r := h.postJSON("/approve/r/"+batch.RequestID+"/begin", in); r.Code != http.StatusConflict || !strings.Contains(r.Body, `"error":"changed"`) {
		t.Errorf("a batch with a stale message hash: %d %s", r.Code, r.Body)
	}
	in["items"] = rendered[:2]
	if r := h.postJSON("/approve/r/"+batch.RequestID+"/begin", in); r.Code != http.StatusConflict || !strings.Contains(r.Body, `"error":"changed"`) {
		t.Errorf("a batch with a message left out of the rendered set: %d %s", r.Code, r.Body)
	}
	for _, rid := range []string{id, batch.RequestID} {
		if r := h.request(rid); r.Status != store.StatusPending || r.FromConfirmedAt != nil || r.Receipt != nil {
			t.Errorf("%s after refused begins: %+v", rid, r)
		}
	}
	// With the right hashes the same begin is accepted.
	if r := h.decide(id, "approve"); r.Code != http.StatusOK {
		t.Fatalf("approve with the live hash: %d %s", r.Code, r.Body)
	}
}

// Every begin carries the client's hashes; none is accepted without them.
func TestBeginRequiresClientPayloadSha(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	id := h.create(sendBody(work, sendOpts{})).RequestID
	batch, _, _ := h.batchOf(work, "one", "two")
	for _, rid := range []string{id, batch.RequestID} {
		for _, action := range []string{"approve", "deny"} {
			for name, mutate := range map[string]func(map[string]any){
				"no items":    func(in map[string]any) { delete(in, "items") },
				"null items":  func(in map[string]any) { in["items"] = nil },
				"empty items": func(in map[string]any) { in["items"] = []store.BoundItem{} },
			} {
				in := h.beginBody(rid, action)
				mutate(in)
				r := h.postJSON("/approve/r/"+rid+"/begin", in)
				if r.Code != http.StatusBadRequest || !strings.Contains(r.Body, "items_required") {
					t.Errorf("%s %s with %s: %d %s, want 400 items_required", rid, action, name, r.Code, r.Body)
				}
			}
		}
		if r := h.request(rid); r.FromConfirmedAt != nil {
			t.Errorf("%s: a begin without hashes recorded the FROM confirmation", rid)
		}
	}
}

// What the client rendered is stored in the challenge and checked again when
// the passkey answers: a challenge bound to a hash that is not the live one
// does not decide anything, even with a valid assertion.
func TestFinishRechecksBoundSha(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	ctx := context.Background()
	id := h.create(sendBody(work, sendOpts{})).RequestID
	deny := func(items []store.BoundItem) []byte {
		ca, err := h.wa.BeginAssertion(ctx, owner, webauthn.Binding{
			Purpose: webauthn.PurposeDeny, RequestID: id, PayloadSHA256: h.request(id).PayloadSHA256, Items: items,
		})
		if err != nil {
			t.Fatal(err)
		}
		return h.auth.Assert(ca)
	}
	for name, items := range map[string][]store.BoundItem{"stale hash": staleItems(h, id), "no items": nil} {
		if r := h.post("/approve/r/"+id+"/finish", deny(items)); r.Code != http.StatusForbidden {
			t.Errorf("a challenge bound to %s: %d %s, want 403", name, r.Code, r.Body)
		}
		if h.request(id).Status != store.StatusPending {
			t.Fatalf("a challenge bound to %s decided the request", name)
		}
	}
	if r := h.post("/approve/r/"+id+"/finish", deny(h.rendered(id))); r.Code != http.StatusOK {
		t.Fatalf("a challenge bound to the live hash: %d %s", r.Code, r.Body)
	}
}

// Deny is still a passkey ceremony (D8): begin issues a user-verified
// challenge and nothing is denied until the assertion is verified.
func TestDenyStillRequiresPasskey(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	id := h.create(sendBody(work, sendOpts{})).RequestID
	body, begin := h.assertionFor(id, "deny")
	if body == nil {
		t.Fatalf("deny begin: %d %s", begin.Code, begin.Body)
	}
	if h.request(id).Status != store.StatusPending {
		t.Fatal("begin alone denied the request")
	}
	if r := h.post("/approve/r/"+id+"/finish", []byte(`{}`)); r.Code == http.StatusOK {
		t.Fatalf("a finish without an assertion denied the request: %s", r.Body)
	}
	h.auth.UserVerified = false
	if r := h.decide(id, "deny"); r.Code != http.StatusForbidden {
		t.Fatalf("a deny without user verification: %d %s, want 403", r.Code, r.Body)
	}
	h.auth.UserVerified = true
	if h.request(id).Status != store.StatusPending {
		t.Fatal("a rejected assertion denied the request")
	}
	if r := h.post("/approve/r/"+id+"/finish", body); r.Code != http.StatusOK {
		t.Fatalf("deny with the passkey assertion: %d %s", r.Code, r.Body)
	}
	if h.request(id).Status != store.StatusDenied {
		t.Fatalf("status = %s, want denied", h.request(id).Status)
	}
}

// The hashes a page embeds are the ones its script echoes on begin: a begin
// built only from the rendered page's data attributes is accepted, and one
// built from a different page's attributes is not.
func TestPageEmbeddedHashesDriveBegin(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	attr := func(page, name string) string {
		m := regexp.MustCompile(` ` + name + `="([^"]*)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("page lacks %s", name)
		}
		return m[1]
	}
	a := h.create(sendBody(work, sendOpts{Draft: "a"})).RequestID
	b := h.create(sendBody(work, sendOpts{Draft: "b"})).RequestID
	pageA, pageB := h.get("/approve/r/"+a).Body, h.get("/approve/r/"+b).Body
	fromPage := func(page string) map[string]any {
		return map[string]any{"action": "approve", "confirm_from": []string{attr(page, "data-from")},
			"items": []store.BoundItem{{ID: attr(page, "data-id"), PayloadSHA256: attr(page, "data-sha")}}}
	}
	mixed := fromPage(pageA)
	mixed["items"] = []store.BoundItem{{ID: a, PayloadSHA256: attr(pageB, "data-sha")}}
	if r := h.postJSON("/approve/r/"+a+"/begin", mixed); r.Code != http.StatusConflict {
		t.Fatalf("another page's hash: %d %s", r.Code, r.Body)
	}
	if body, begin := h.assertionWith(a, fromPage(pageA)); body == nil {
		t.Fatalf("a begin from the page's own attributes: %d %s", begin.Code, begin.Body)
	}
	batch, _, _ := h.batchOf(work, "one", "two")
	bp := h.get("/approve/r/" + batch.RequestID).Body
	items := []store.BoundItem{{ID: attr(bp, "data-id"), PayloadSHA256: attr(bp, "data-sha")}}
	for _, m := range regexp.MustCompile(`class="batch-item" data-id="([^"]*)" data-sha="([^"]*)"`).FindAllStringSubmatch(bp, -1) {
		items = append(items, store.BoundItem{ID: m[1], PayloadSHA256: m[2]})
	}
	if len(items) != 3 {
		t.Fatalf("batch page items = %d, want 3", len(items))
	}
	in := map[string]any{"action": "approve", "confirm_from": []string{attr(bp, "data-from")}, "items": items}
	if body, begin := h.assertionWith(batch.RequestID, in); body == nil {
		t.Fatalf("a batch begin from the page's own attributes: %d %s", begin.Code, begin.Body)
	}
}
