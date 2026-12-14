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

// A creator whose slot was taken between its read and its write retries on the
// next free slot; both requests end up holding one.
func TestSignInSlotTakenBetweenReadAndWriteRetries(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		hook := &beforeTransact{Backend: e.b}
		hook.hook = func() {
			if _, ok, err := e.st.CreateSignIn(ctx, signInReq(e, "apr_first", "one"), nil); err != nil || !ok {
				t.Errorf("the other creator: %v %v", ok, err)
			}
		}
		loser := store.NewWithClock(hook, sealer(t), e.clk.now)
		got, ok, err := loser.CreateSignIn(ctx, signInReq(e, "apr_second", "one"), nil)
		if err != nil || !ok || got.ID != "apr_second" {
			t.Fatalf("the retrying creator: %+v %v %v", got, ok, err)
		}
		for _, id := range []string{"apr_first", "apr_second"} {
			if _, err := e.st.GetRequest(ctx, id); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
		// Both hold a slot of their own: the client has room for 3 more, no more.
		for i := 2; i < store.MaxOpenSignInsPerClient; i++ {
			if _, _, err := e.st.CreateSignIn(ctx, signInReq(e, fmt.Sprint("apr_x", i), "one"), nil); err != nil {
				t.Fatalf("create %d: %v", i, err)
			}
		}
		if _, _, err := e.st.CreateSignIn(ctx, signInReq(e, "apr_over", "one"), nil); !errors.Is(err, store.ErrSignInsFull) {
			t.Fatalf("past the client cap: %v", err)
		}
	})
}

// Two creators with the same idempotency key: the one that lost the race
// answers with the winner's request, or refuses a key reused for other bytes.
func TestCreateRacingOnTheSameKeyReturnsTheWinner(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		hook := &beforeTransact{Backend: e.b}
		hook.hook = func() {
			if _, ok, err := e.st.CreateRequest(ctx, mkReq("apr_win", "k", "email-send", now), []byte("x")); err != nil || !ok {
				t.Errorf("the winner: %v %v", ok, err)
			}
		}
		loser := store.NewWithClock(hook, sealer(t), e.clk.now)
		same := mkReq("apr_lose", "k", "email-send", now)
		same.PayloadSHA256 = "sha-apr_win" // the same request, retried
		got, created, err := loser.CreateRequest(ctx, same, []byte("x"))
		if err != nil || created || got.ID != "apr_win" {
			t.Fatalf("the losing creator: %+v created=%v err=%v, want the winner's request", got, created, err)
		}

		hook = &beforeTransact{Backend: e.b}
		hook.hook = func() {
			if _, ok, err := e.st.CreateRequest(ctx, mkReq("apr_win2", "k2", "email-send", now), []byte("x")); err != nil || !ok {
				t.Errorf("the winner: %v %v", ok, err)
			}
		}
		loser = store.NewWithClock(hook, sealer(t), e.clk.now)
		other := mkReq("apr_lose2", "k2", "email-send", now)
		other.PayloadSHA256 = "different"
		if _, _, err := loser.CreateRequest(ctx, other, []byte("x")); !errors.Is(err, store.ErrIdempotencyReuse) {
			t.Fatalf("a key reused for other bytes: %v", err)
		}
	})
}
