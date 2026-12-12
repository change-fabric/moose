package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/approver/store"
)

func bulkItems(t *testing.T, e env, n int) []store.BoundItem {
	t.Helper()
	var items []store.BoundItem
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("apr_bulk%02d", i)
		r := create(t, e, id, "k-"+id, "email-send")
		items = append(items, store.BoundItem{ID: id, PayloadSHA256: r.PayloadSHA256, AccountID: r.AccountID})
	}
	return items
}

// 25 requests are decided in one Transact, on SQLite and on DynamoDB, which
// caps a transaction at 100 writes.
func TestBulkFitsOneTransaction(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		items := bulkItems(t, e, store.MaxBulk)
		now := e.clk.now()
		c := store.Challenge{Hash: store.Hash("c1"), Purpose: "bulk-approve", Owner: "owner", RequestID: "bulk", Items: items, Expires: now.Add(store.ChallengeTTL)}
		err := e.st.PutBulkChallengeConfirmingFrom(ctx, c, now, func(store.Request) (bool, error) { return true, nil })
		if err != nil {
			t.Fatalf("begin 25: %v", err)
		}
		for _, it := range items {
			if r, _ := e.st.GetRequest(ctx, it.ID); r.FromConfirmedAt == nil {
				t.Fatalf("%s: FROM not recorded", it.ID)
			}
		}
		v0, _ := e.st.Version(ctx, "owner")
		done, err := e.st.ApproveMany(ctx, items, now, func(store.Request) bool { return true }, signFn(t, signer(t), now))
		if err != nil || len(done) != store.MaxBulk {
			t.Fatalf("approve 25: %d %v", len(done), err)
		}
		if v1, _ := e.st.Version(ctx, "owner"); v1 != v0+1 {
			t.Errorf("version moved %d -> %d, want one bump for the whole bulk", v0, v1)
		}
		for _, it := range done {
			if it.Receipt == nil || it.Status != store.StatusApproved {
				t.Errorf("%s: %+v", it.ID, it)
			}
		}
		if _, err := e.st.TakeChallenge(ctx, c.Hash, now); err != nil {
			t.Errorf("the challenge is stored with the begin: %v", err)
		}
	})
}

// One item that is no longer what was shown stops the whole bulk, and nothing
// is written.
func TestApproveManyIsAllOrNothing(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		items := bulkItems(t, e, 3)
		now := e.clk.now()
		sign := signFn(t, signer(t), now)
		yes := func(store.Request) bool { return true }

		// FROM was never confirmed.
		if _, err := e.st.ApproveMany(ctx, items, now, yes, sign); !errors.Is(err, store.ErrNeedsFromConfirm) {
			t.Fatalf("without FROM: %v", err)
		}
		c := store.Challenge{Hash: store.Hash("c2"), Purpose: "bulk-approve", Owner: "owner", RequestID: "bulk", Items: items, Expires: now.Add(store.ChallengeTTL)}
		if err := e.st.PutBulkChallengeConfirmingFrom(ctx, c, now, func(store.Request) (bool, error) { return true, nil }); err != nil {
			t.Fatal(err)
		}
		// A changed hash.
		bad := append([]store.BoundItem(nil), items...)
		bad[2].PayloadSHA256 = "something-else"
		if _, err := e.st.ApproveMany(ctx, bad, now, yes, sign); !errors.Is(err, store.ErrChanged) {
			t.Fatalf("changed hash: %v", err)
		}
		// One already denied.
		if _, err := e.st.Deny(ctx, items[1].ID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.ApproveMany(ctx, items, now, yes, sign); !errors.Is(err, store.ErrInvalidTransition) {
			t.Fatalf("a denied item: %v", err)
		}
		// One expired.
		if _, err := e.st.ApproveMany(ctx, items, now.Add(store.RequestLifetime+time.Second), yes, sign); !errors.Is(err, store.ErrExpired) && !errors.Is(err, store.ErrInvalidTransition) {
			t.Fatalf("expired: %v", err)
		}
		for _, id := range []string{items[0].ID, items[2].ID} {
			if r, _ := e.st.GetRequest(ctx, id); r.Status != store.StatusPending || r.Receipt != nil {
				t.Errorf("%s was written by a refused bulk: %+v", id, r)
			}
		}
		// Begin also refuses a bulk past the cap or with a request that moved.
		big := store.Challenge{Hash: store.Hash("c3"), Items: make([]store.BoundItem, store.MaxBulk+1)}
		if err := e.st.PutBulkChallengeConfirmingFrom(ctx, big, now, func(store.Request) (bool, error) { return true, nil }); err == nil {
			t.Error("a 26-item bulk challenge was stored")
		}
	})
}

func TestHistoryPageCursor(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		for i := 0; i < 7; i++ {
			create(t, e, fmt.Sprintf("apr_h%d", i), fmt.Sprintf("hk%d", i), "email-send")
			e.clk.add(time.Second)
		}
		var got []string
		cursor := ""
		for {
			page, next, err := e.st.HistoryPage(ctx, "owner", cursor, 3, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range page {
				got = append(got, h.ID)
			}
			if next == "" {
				break
			}
			cursor = next
		}
		if len(got) != 7 || got[0] != "apr_h6" || got[6] != "apr_h0" {
			t.Fatalf("pages = %v, want all 7 newest first", got)
		}
		skip, _, _ := e.st.HistoryPage(ctx, "owner", "", 50, func(h store.HistoryEntry) bool { return h.ID != "apr_h3" })
		if len(skip) != 6 {
			t.Errorf("filter kept %d, want 6", len(skip))
		}
	})
}
