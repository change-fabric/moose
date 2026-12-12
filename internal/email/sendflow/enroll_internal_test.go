package sendflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/api"
)

func TestEnrollChunksFitOneTransactionEach(t *testing.T) {
	addrs := func(p string, n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("%s%03d@x.org", p, i))
		}
		return out
	}
	for _, tc := range []struct{ trust, known, chunks int }{
		// Within the cap: always one batch, whatever the known count.
		{0, 0, 0}, {0, 5, 1}, {50, 10, 1}, {50, 50, 1},
		// Over the cap (requests made before it): split.
		{100, 0, 2}, {120, 30, 3}, {51, 60, 2}, {50 + 51, 99, 4},
	} {
		cs := enrollChunks(addrs("t", tc.trust), addrs("k", tc.known), false)
		if len(cs) != tc.chunks {
			t.Errorf("%d trust, %d known: %d chunks, want %d", tc.trust, tc.known, len(cs), tc.chunks)
		}
		nt, nk := 0, 0
		for _, c := range cs {
			if tc.trust > store.MaxContactBatch && (len(c.trust) > store.MaxContactBatch || 1+len(c.trust)+len(c.known) > store.MaxTransactWrites) {
				t.Errorf("%d trust, %d known: chunk of %d trust, %d known is too large", tc.trust, tc.known, len(c.trust), len(c.known))
			}
			nt, nk = nt+len(c.trust), nk+len(c.known)
		}
		if nt != tc.trust || nk != tc.known {
			t.Errorf("chunks hold %d trust, %d known, want %d, %d", nt, nk, tc.trust, tc.known)
		}
	}
}

// failChunk fails the contact batch with one claim id, once.
type failChunk struct {
	store.Store
	id string
}

func (f *failChunk) ApplyContactBatch(ctx context.Context, row store.ContactBatchRow, addrs []string) (store.ContactBatchRow, error) {
	if row.RequestID == f.id {
		f.id = ""
		return store.ContactBatchRow{}, errors.New("store down")
	}
	return f.Store.ApplyContactBatch(ctx, row, addrs)
}

// A request made before the request-time cap can hold more trust changes
// than one batch. Enrollment applies them in batches, each all or none, and
// records a result per address; a failed batch fails the whole enrollment,
// and the retry keeps the batches already applied.
func TestEnrollAppliesALegacyRequestOverTheCapInBatches(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := store.Account{Owner: "owner", ID: "acc_one", Address: "me@example.com"}
	var pl api.EmailSendPayload
	for i := range 100 {
		addr := fmt.Sprintf("u%03d@x.org", i)
		pl.Recipients = append(pl.Recipients, addr)
		pl.TrustChanges = append(pl.TrustChanges, api.TrustChange{Address: addr, To: "trusted"})
	}
	if err := st.PutContact(ctx, store.Contact{AccountID: a.ID, Address: "u075@x.org", Trust: store.TrustBlocked}); err != nil {
		t.Fatal(err)
	}
	fc := &failChunk{Store: st, id: "req1#1"}
	s := &Service{Store: fc, Now: func() time.Time { return time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC) }}
	ap := store.Approval{ID: "req1"}
	if _, err := s.enroll(ctx, ap, a, pl); err == nil {
		t.Fatal("a failed batch did not fail the enrollment")
	}
	if c, _ := st.GetContact(ctx, a.ID, "u000@x.org"); c.Trust != store.TrustTrusted {
		t.Fatalf("the first batch did not land whole: %+v", c)
	}
	if _, err := st.GetContact(ctx, a.ID, "u050@x.org"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("the failed batch wrote a contact")
	}
	results, err := s.enroll(ctx, ap, a, pl)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 100 {
		t.Fatalf("results = %d, want 100", len(results))
	}
	for i, r := range results {
		want := store.TrustResultTrusted
		if i == 75 {
			want = store.TrustResultKeptBlocked
		}
		if r.AddressSHA256 != store.AddressSHA256(fmt.Sprintf("u%03d@x.org", i)) || r.Result != want {
			t.Fatalf("result %d = %+v, want %s", i, r, want)
		}
	}
	if c, _ := st.GetContact(ctx, a.ID, "u075@x.org"); c.Trust != store.TrustBlocked {
		t.Fatalf("a block was overwritten: %+v", c)
	}
	again, err := s.enroll(ctx, ap, a, pl)
	if err != nil || len(again) != 100 || again[75].Result != store.TrustResultKeptBlocked {
		t.Fatalf("a repeat enrollment = %d results, %v", len(again), err)
	}
}

// A request made before the cap with 50 or fewer trust changes but many
// recipients with no contact can need more writes than one batch; the store
// refuses that batch and enrollment falls back to split batches.
func TestEnrollFallsBackToSplitBatchesWhenOneIsTooLarge(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := store.Account{Owner: "owner", ID: "acc_one", Address: "me@example.com"}
	var pl api.EmailSendPayload
	for i := range 50 {
		addr := fmt.Sprintf("t%03d@x.org", i)
		pl.Recipients = append(pl.Recipients, addr)
		pl.TrustChanges = append(pl.TrustChanges, api.TrustChange{Address: addr, To: "trusted"})
	}
	for i := range 60 {
		pl.Recipients = append(pl.Recipients, fmt.Sprintf("k%03d@x.org", i))
	}
	s := &Service{Store: st, Now: func() time.Time { return time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC) }}
	results, err := s.enroll(ctx, store.Approval{ID: "req1"}, a, pl)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 50 {
		t.Fatalf("results = %d, want 50", len(results))
	}
	for _, r := range results {
		if r.Result != store.TrustResultTrusted {
			t.Fatalf("result = %+v", r)
		}
	}
	if c, _ := st.GetContact(ctx, a.ID, "k059@x.org"); c.Trust != store.TrustKnown {
		t.Fatalf("last known mark = %+v", c)
	}
	if _, err := st.GetContactBatch(ctx, "req1#1"); err != nil {
		t.Fatalf("no second batch: %v", err)
	}
}
