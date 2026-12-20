package approver_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/approver/store"
)

type selEntry struct{ ID, Status string }

func (s *apiSess) selection(sel string) []selEntry {
	s.h.t.Helper()
	r := s.get(qapi + "queue?select=" + url.QueryEscape(sel))
	if r.Code != http.StatusOK {
		s.h.t.Fatalf("queue?select: %d %s", r.Code, r.Body)
	}
	var out struct{ Selection []selEntry }
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
		s.h.t.Fatal(err)
	}
	return out.Selection
}

// A bundle link only pre-selects: the owner's pending ids come back selected,
// an id the owner has but that is decided comes back not_pending, anything
// else is unknown, and nothing is approved. Without a session it is refused.
func TestQueueSelectLinkPreselects(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	cs := h.sends(work, 3, "q")
	done := h.sends(work, 1, "d")[0]
	h.approveSend(done.RequestID)

	sel := strings.Join([]string{cs[0].RequestID, cs[2].RequestID, done.RequestID, "nope", cs[0].RequestID, "bad id!"}, ",")
	got := s.selection(sel)
	want := []selEntry{{cs[0].RequestID, "selected"}, {cs[2].RequestID, "selected"}, {done.RequestID, "not_pending"}, {"nope", "unknown"}}
	if len(got) != len(want) {
		t.Fatalf("selection = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("selection[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, c := range cs {
		if h.status(c.RequestID) != store.StatusPending {
			t.Errorf("%s = %s: the link must not decide anything", c.RequestID, h.status(c.RequestID))
		}
	}
	// More than MaxBulk ids: only the first MaxBulk are looked at.
	many := make([]string, 40)
	for i := range many {
		many[i] = "id" + strings.Repeat("x", i+1)
	}
	if n := len(s.selection(strings.Join(many, ","))); n != store.MaxBulk {
		t.Errorf("a link of 40 ids yields %d entries, want %d", n, store.MaxBulk)
	}
	// No session: no selection, no data.
	if r := h.get(qapi + "queue?select=" + cs[0].RequestID); r.Code != http.StatusUnauthorized {
		t.Errorf("signed out = %d, want 401", r.Code)
	}
}

// Two Gmail accounts and a Proton-style account, six requests made in three
// separate calls: the link selects exactly those six, and one bulk ceremony
// approves all six with six receipts. The link adds nothing the tap signs.
func TestBundleLinkMixedGmailProtonSelectsSixAndOneTapApprovesSix(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	proton := acct{"acc_proton", "Proton", "alice@proton.example", "Alice", 2, "", ""}
	other := h.sends(work, 1, "extra") // pending, but not in the bundle
	var all []string
	for i, a := range []acct{work, personal, proton} {
		all = append(all, ids(h.sends(a, 2, "m"+string(rune('a'+i)))...)...)
	}
	got := s.selection(strings.Join(all, ","))
	if len(got) != 6 {
		t.Fatalf("selection = %+v", got)
	}
	for _, e := range got {
		if e.Status != "selected" {
			t.Errorf("%s = %s", e.ID, e.Status)
		}
	}
	res := s.bulkApprove(all)
	if res.Code != http.StatusOK {
		t.Fatalf("bulk approve = %d %s", res.Code, res.Body)
	}
	var out struct {
		Approved int
		Results  []struct{ ID, Status string }
	}
	_ = json.Unmarshal([]byte(res.Body), &out)
	if out.Approved != 6 || len(out.Results) != 6 {
		t.Fatalf("results = %s", res.Body)
	}
	for _, id := range all {
		st, err := h.client.Status(t.Context(), id)
		if err != nil || st.Receipt == nil || st.Status != store.StatusApproved {
			t.Errorf("%s: status %+v, err %v: want an approval with a receipt", id, st, err)
		}
	}
	if h.status(other[0].RequestID) != store.StatusPending {
		t.Error("a request outside the bundle was approved")
	}
}

// An item that expires after the link was built reads not_pending on the next
// look, so the owner sees it was left out and the tap cannot include it.
func TestQueueSelectLinkReportsExpiredItem(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	old := h.create(sendBody(work, sendOpts{Draft: "old"}))
	h.advance(10 * time.Minute)
	fresh := h.create(sendBody(work, sendOpts{Draft: "fresh"}))
	link := old.RequestID + "," + fresh.RequestID
	for _, e := range s.selection(link) {
		if e.Status != "selected" {
			t.Fatalf("%s = %s before expiry", e.ID, e.Status)
		}
	}
	h.advance(6 * time.Minute)
	got := s.selection(link)
	if got[0].Status != "not_pending" || got[1].Status != "selected" {
		t.Errorf("after expiry: %+v", got)
	}
}
