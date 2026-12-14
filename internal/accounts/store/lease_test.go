package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
)

func TestSweptKindsAreTheOnesTheSweeperCarriesOut(t *testing.T) {
	for kind, want := range map[string]bool{
		store.KindAccountInviteEnable: true, store.KindContactTrustBatch: true,
		store.KindEmailSend: true, store.KindEmailSendBatch: true, store.KindAccountSendEnable: true,
		store.KindDashboardSession: false, store.KindCalendarInvite: false,
	} {
		if got := store.SweptKind(kind); got != want {
			t.Errorf("SweptKind(%s) = %v, want %v", kind, got, want)
		}
	}
}

func TestLeaseOnAClaimedSendIsNeverStolenWhileLiveAndDispatchMarksItself(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	if err := st.ClaimSend(ctx, store.SendRow{RequestID: "r1", Owner: "pat", AccountID: "acc_1", Created: now}, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LeaseSend(ctx, "r1", "w_a", time.Minute, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LeaseSend(ctx, "r1", "w_b", time.Minute, now.Add(30*time.Second)); !errors.Is(err, store.ErrLeaseHeld) {
		t.Fatalf("a live lease was taken: %v", err)
	}
	if row, err := st.LeaseSend(ctx, "r1", "w_b", time.Minute, now.Add(time.Minute)); err != nil || row.LeaseOwner != "w_b" {
		t.Fatalf("an expired lease was not taken over: %+v, %v", row, err)
	}
	row, err := st.AdvanceSend(ctx, "r1", store.SendClaimed, store.SendDispatching, "", now.Add(2*time.Minute))
	if err != nil || row.DispatchStarted.IsZero() {
		t.Fatalf("dispatching = %+v, %v, want dispatch_started written", row, err)
	}
	if _, err := st.LeaseSend(ctx, "r1", "w_c", time.Minute, now.Add(time.Hour)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a dispatching row was leased: %v", err)
	}
}
