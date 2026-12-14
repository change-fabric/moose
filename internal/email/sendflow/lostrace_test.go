package sendflow_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// beaten puts a second caller between a call's claim and its next conditional
// write: other runs once, just before the first AdvanceSend or
// ApplyContactBatch, so that write finds the ledger already moved. The
// concurrent-status tests reach these branches only when the scheduler
// interleaves the callers, which made statement coverage flap; this reaches
// them every run.
type beaten struct {
	store.Store
	onClaim bool // run other before ClaimSend instead of before the advance
	once    sync.Once
	other   func()
	advance error // returned by AdvanceSend instead of forwarding
	getErr  error // returned by GetSend once other has run
	fired   atomic.Bool
}

func (b *beaten) run() {
	b.once.Do(func() { b.other(); b.fired.Store(true) })
}

func (b *beaten) ClaimSend(ctx context.Context, row store.SendRow, capLimit int) error {
	if b.onClaim {
		b.run()
	}
	return b.Store.ClaimSend(ctx, row, capLimit)
}

func (b *beaten) AdvanceSend(ctx context.Context, id, from, to, msgID string, now time.Time) (store.SendRow, error) {
	if !b.onClaim {
		b.run()
	}
	if b.advance != nil {
		return store.SendRow{}, b.advance
	}
	return b.Store.AdvanceSend(ctx, id, from, to, msgID, now)
}

func (b *beaten) GetSend(ctx context.Context, id string) (store.SendRow, error) {
	if b.getErr != nil && b.fired.Load() {
		return store.SendRow{}, b.getErr
	}
	return b.Store.GetSend(ctx, id)
}

func (b *beaten) ApplyContactBatch(ctx context.Context, row store.ContactBatchRow, addrs []string) (store.ContactBatchRow, error) {
	b.run()
	return b.Store.ApplyContactBatch(ctx, row, addrs)
}

// lostTo returns a copy of the rig's service whose store is b.
func lostTo(r *rig, b *beaten) *sendflow.Service {
	slow := *r.svc
	b.Store = r.svc.Store
	slow.Store = b
	return &slow
}

func TestLostRaceToAFinishedSendReportsItsOutcome(t *testing.T) {
	for name, mk := range map[string]func(t *testing.T) *rig{
		"plain":  func(t *testing.T) *rig { return newRig(t, true) },
		"native": func(t *testing.T) *rig { r, _, _ := newNativeRig(t, true); return r },
	} {
		t.Run(name, func(t *testing.T) {
			r := mk(t)
			id := r.approved(r.draft("ann@example.com", "s", "b"))
			plain := *r.svc
			b := &beaten{other: func() {
				if out, err := plain.Status(ctx, "pat", id); err != nil || out.Status != store.SendSent {
					t.Errorf("the other call: %+v, %v", out, err)
				}
			}}
			out, err := lostTo(r, b).Status(ctx, "pat", id)
			if err != nil || out.Status != store.SendSent {
				t.Fatalf("the losing call: %+v, %v, want the winner's sent", out, err)
			}
			if n := len(r.prov.SentMessages()); n != 1 && name == "plain" {
				t.Fatalf("%d messages sent, want 1", n)
			}
		})
	}
}

func TestLostRaceToASendInFlightIsAlreadyClaimed(t *testing.T) {
	for name, mk := range map[string]struct {
		rig  func(t *testing.T) *rig
		from string
		to   string
	}{
		"plain":  {func(t *testing.T) *rig { return newRig(t, true) }, store.SendClaimed, store.SendDispatching},
		"native": {func(t *testing.T) *rig { r, _, _ := newNativeRig(t, true); return r }, store.SendClaimed, store.SendStaging},
	} {
		t.Run(name, func(t *testing.T) {
			r := mk.rig(t)
			id := r.approved(r.draft("ann@example.com", "s", "b"))
			b := &beaten{other: func() {
				if _, err := r.st.AdvanceSend(ctx, id, mk.from, mk.to, "", r.clk.Now()); err != nil {
					t.Errorf("the other call's advance: %v", err)
				}
			}}
			out, err := lostTo(r, b).Status(ctx, "pat", id)
			if err != nil || out.Status != sendflow.StatusAlreadyClaimed || out.State != mk.to {
				t.Fatalf("the losing call: %+v, %v, want already_claimed in %s", out, err, mk.to)
			}
			if n := len(r.prov.SentMessages()); n != 0 {
				t.Fatalf("%d messages sent by the loser, want 0", n)
			}
		})
	}
}

// A claim that finds the row already written reports the winner's outcome,
// or already_claimed while the winner is still working.
func TestLostRaceAtTheClaimReportsTheWinner(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("ann@example.com", "s", "b"))
	plain := *r.svc
	b := &beaten{onClaim: true, other: func() {
		if out, err := plain.Status(ctx, "pat", id); err != nil || out.Status != store.SendSent {
			t.Errorf("the other call: %+v, %v", out, err)
		}
	}}
	if out, err := lostTo(r, b).Status(ctx, "pat", id); err != nil || out.Status != store.SendSent {
		t.Fatalf("the losing call: %+v, %v, want the winner's sent", out, err)
	}
	if n := len(r.prov.SentMessages()); n != 1 {
		t.Fatalf("%d messages sent, want 1", n)
	}

	r = newRig(t, true)
	id = r.approved(r.draft("ann@example.com", "s", "b"))
	b = &beaten{onClaim: true, other: func() {
		row := store.SendRow{RequestID: id, Owner: "pat", AccountID: r.acct.ID, Created: r.clk.Now()}
		if err := r.st.ClaimSend(ctx, row, r.acct.HourlyCap); err != nil {
			t.Errorf("the other call's claim: %v", err)
		}
	}}
	out, err := lostTo(r, b).Status(ctx, "pat", id)
	if err != nil || out.Status != sendflow.StatusAlreadyClaimed || out.State != store.SendClaimed {
		t.Fatalf("the losing call: %+v, %v, want already_claimed in claimed", out, err)
	}

	// With the ledger unreadable the state is unknown but the answer holds.
	r = newRig(t, true)
	id = r.approved(r.draft("ann@example.com", "s", "b"))
	b = &beaten{onClaim: true, getErr: errors.New("ledger offline"), other: func() {
		row := store.SendRow{RequestID: id, Owner: "pat", AccountID: r.acct.ID, Created: r.clk.Now()}
		if err := r.st.ClaimSend(ctx, row, r.acct.HourlyCap); err != nil {
			t.Errorf("the other call's claim: %v", err)
		}
	}}
	out, err = lostTo(r, b).Status(ctx, "pat", id)
	if err != nil || out.Status != sendflow.StatusAlreadyClaimed || out.State != "" {
		t.Fatalf("with the ledger unreadable: %+v, %v", out, err)
	}
	if n := len(r.prov.SentMessages()); n != 0 {
		t.Fatalf("%d messages sent by a loser, want 0", n)
	}
}

func TestLostRaceWithAnUnreadableLedgerFailsClosed(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("ann@example.com", "s", "b"))
	b := &beaten{other: func() {
		if _, err := r.st.AdvanceSend(ctx, id, store.SendClaimed, store.SendDispatching, "", r.clk.Now()); err != nil {
			t.Errorf("the other call's advance: %v", err)
		}
	}, getErr: errors.New("ledger offline")}
	if _, err := lostTo(r, b).Status(ctx, "pat", id); err == nil || !strings.Contains(err.Error(), "read the send ledger") {
		t.Fatalf("err = %v, want could not read the send ledger", err)
	}
}

func TestAnAdvanceFailureOtherThanAConflictIsInternal(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("ann@example.com", "s", "b"))
	b := &beaten{other: func() {}, advance: errors.New("ledger offline")}
	if _, err := lostTo(r, b).Status(ctx, "pat", id); err == nil || !strings.Contains(err.Error(), "update the send ledger") {
		t.Fatalf("err = %v, want could not update the send ledger", err)
	}
	if n := len(r.prov.SentMessages()); n != 0 {
		t.Fatalf("%d messages sent, want 0", n)
	}
}

func TestContactsApplyLostToAnotherCallReportsApplied(t *testing.T) {
	r := newRig(t, true)
	p := r.propose("a@x.com", "b@x.com")
	r.ap.Approve(p.RequestID)
	plain := *r.svc
	b := &beaten{other: func() {
		if out, err := plain.ContactsStatus(ctx, "pat", p.RequestID); err != nil || out.Status != sendflow.ContactsApplied {
			t.Errorf("the other call: %+v, %v", out, err)
		}
	}}
	out, err := lostTo(r, b).ContactsStatus(ctx, "pat", p.RequestID)
	if err != nil || out.Status != sendflow.ContactsApplied || len(out.Applied) != 2 {
		t.Fatalf("the losing call: %+v, %v", out, err)
	}
}
