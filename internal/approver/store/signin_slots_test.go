package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/change-fabric/moose/internal/approver/store"
)

func signInReq(e env, id, client string) store.Request {
	r := mkReq(id, "key-"+id, "dashboard-session", e.clk.now())
	r.AccountID, r.FromAddress, r.ClientID = "", "", client
	return r
}

// Concurrent creators cannot push past a cap: the slot claim is in the
// request's own transaction.
func TestSignInSlotsHoldUnderConcurrency(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		var wg sync.WaitGroup
		var mu sync.Mutex
		created, full := 0, 0
		for i := range 3 * store.MaxOpenSignInsPerClient {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, ok, err := e.st.CreateSignIn(ctx, signInReq(e, fmt.Sprint("apr_c", i), "one"), nil)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil && ok:
					created++
				case errors.Is(err, store.ErrSignInsFull), errors.Is(err, store.ErrConflict):
					full++
				default:
					t.Errorf("create %d: %v", i, err)
				}
			}()
		}
		wg.Wait()
		if created != store.MaxOpenSignInsPerClient {
			t.Fatalf("created %d concurrently, want exactly %d", created, store.MaxOpenSignInsPerClient)
		}
		// The total cap holds across clients, a replay takes no slot, and
		// slots come back when their requests expire.
		for i := store.MaxOpenSignInsPerClient; i < store.MaxOpenSignIns; i++ {
			if _, _, err := e.st.CreateSignIn(ctx, signInReq(e, fmt.Sprint("apr_t", i), fmt.Sprint("c", i/store.MaxOpenSignInsPerClient)), nil); err != nil {
				t.Fatalf("create %d: %v", i, err)
			}
		}
		if _, _, err := e.st.CreateSignIn(ctx, signInReq(e, "apr_over", "fresh"), nil); !errors.Is(err, store.ErrSignInsFull) {
			t.Fatalf("past the total: %v", err)
		}
		replay := signInReq(e, "apr_replay", "c1")
		replay.IdempotencyKey, replay.PayloadSHA256 = "key-apr_t5", "sha-apr_t5"
		if got, ok, err := e.st.CreateSignIn(ctx, replay, nil); err != nil || ok || got.ID != "apr_t5" {
			t.Fatalf("replay at the cap: created %v, %v", ok, err)
		}
		e.clk.add(store.RequestLifetime)
		if _, ok, err := e.st.CreateSignIn(ctx, signInReq(e, "apr_after", "fresh"), nil); err != nil || !ok {
			t.Fatalf("after expiry: %v %v", ok, err)
		}
	})
}
