package sendflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/sendflow"
)

func TestBundleStatusesAndLink(t *testing.T) {
	r := newRig(t, true)
	a := r.request(r.draft("a@example.com", "a", "b"))
	b := r.request(r.draft("b@example.com", "b", "b"))
	r.ap.Deny(b.RequestID)

	got := r.svc.Bundle(ctx, "pat", []string{a.RequestID, b.RequestID, "nope", a.RequestID, " "})
	want := map[string]string{a.RequestID: sendflow.SelectionSelected, b.RequestID: sendflow.SelectionNotPending, "nope": sendflow.SelectionUnknown}
	if len(got.Entries) != 3 || got.URL != "" || len(got.Bad) != 2 {
		t.Fatalf("bundle = %+v", got)
	}
	for _, e := range got.Entries {
		if want[e.RequestID] != e.Selection {
			t.Errorf("%s = %s, want %s", e.RequestID, e.Selection, want[e.RequestID])
		}
	}
	if f := r.svc.Bundle(ctx, "someone-else", []string{a.RequestID}); f.Entries[0].Selection != sendflow.SelectionForeign || f.URL != "" {
		t.Errorf("another owner's id: %+v", f)
	}

	ok := r.svc.Bundle(ctx, "pat", []string{a.RequestID})
	if ok.URL != "https://"+strings.TrimPrefix(a.ApprovalURL[:strings.Index(a.ApprovalURL, "/approve/r/")], "https://")+"/approve/queue?select="+a.RequestID {
		t.Errorf("url = %q for approval %q", ok.URL, a.ApprovalURL)
	}

	r.clk.Advance(48 * time.Hour)
	if late := r.svc.Bundle(ctx, "pat", []string{a.RequestID}); late.URL != "" || late.Entries[0].Selection != sendflow.SelectionNotPending {
		t.Errorf("after expiry: %+v", late)
	}
}

func TestBundleRejectsAnExistingBatchID(t *testing.T) {
	r := newRig(t, true)
	batch := r.batch(r.draft("a@example.com", "one", "b"), r.draft("b@example.com", "two", "b"))
	if batch.RequestID == "" {
		t.Fatalf("batch has no request id: %+v", batch)
	}
	got := r.svc.Bundle(ctx, "pat", []string{batch.RequestID})
	if got.URL != "" || len(got.Entries) != 1 || got.Entries[0].Selection != sendflow.SelectionNotPending {
		t.Fatalf("batch id bundled: %+v", got)
	}
}

// A message that belongs to a pending batch is decided with its batch, so a
// bundle link must not promise to select it.
func TestBundleRejectsAPendingBatchChild(t *testing.T) {
	r := newRig(t, true)
	batch := r.batch(r.draft("a@example.com", "one", "b"), r.draft("b@example.com", "two", "b"))
	if len(batch.Items) != 2 {
		t.Fatalf("batch = %+v", batch)
	}
	got := r.svc.Bundle(ctx, "pat", []string{batch.Items[0].RequestID})
	if got.URL != "" || len(got.Entries) != 1 || got.Entries[0].Selection != sendflow.SelectionNotPending {
		t.Fatalf("batch child bundled: %+v", got)
	}
}

// Once the owner denies the batch, its children stand alone again.
func TestBundleAcceptsChildrenOfADeniedBatch(t *testing.T) {
	r := newRig(t, true)
	batch := r.batch(r.draft("a@example.com", "one", "b"), r.draft("b@example.com", "two", "b"))
	r.ap.Deny(batch.RequestID)
	got := r.svc.Bundle(ctx, "pat", []string{batch.Items[0].RequestID})
	if got.URL == "" || got.Entries[0].Selection != sendflow.SelectionSelected {
		t.Fatalf("child of a denied batch: %+v", got)
	}
}
