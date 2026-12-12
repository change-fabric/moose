package sendflow_test

import (
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// AccountUnavailable counts only rows whose account is missing or disabled: a
// claimed row and a submitted row inside the reconcile gap are skipped as
// normal in-flight work and do not count.
func TestSweepCountsAccountUnavailableApartFromInFlightSkips(t *testing.T) {
	r, nat, _ := newNativeRig(t, true)
	nat.HideNext = []int{100}
	inGap := r.approved(r.draft("ann@example.com", "s", "b"))
	r.status(inGap)
	if row := r.row(inGap); row.State != store.SendSubmitted {
		t.Fatalf("setup: %+v", row)
	}
	claim := func(id, account string) {
		raw, _ := r.prov.GetDraftRaw(ctx, r.draft("ann@example.com", id, id))
		st, err := nat.StageDraft(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.st.ClaimSend(ctx, store.SendRow{RequestID: id, Owner: "owner", AccountID: account, Created: r.clk.Now()}, 50); err != nil {
			t.Fatal(err)
		}
		if _, err := r.st.PatchSend(ctx, id, store.SendClaimed, store.SendClaimed, store.SendPatch{StagingID: st.ID}, r.clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	claim("req-claimed", r.acct.ID)
	rep, _ := r.svc.SweepSends(ctx)
	if rep.Skipped < 2 || rep.AccountUnavailable != 0 {
		t.Fatalf("in-flight rows: %+v, want skipped >= 2 and account_unavailable 0", rep)
	}
	claim("req-orphan", "acct-gone")
	rep, _ = r.svc.SweepSends(ctx)
	if rep.AccountUnavailable != 1 {
		t.Fatalf("missing account: %+v, want account_unavailable 1", rep)
	}
}
