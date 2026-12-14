package inviteflow_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/calendar/inviteflow"
)

// beaten puts a second caller ahead of a call's next ledger write: other runs
// once, just before the first ClaimCalendarRequest or AdvanceCalendarRequest
// (whichever the test arms), so that write finds the ledger already moved. The
// concurrent-status tests reach these branches only when the scheduler
// interleaves the callers, which made statement coverage flap; this reaches
// them every run.
type beaten struct {
	store.Store
	onClaim bool // run other before the claim instead of before the advance
	once    sync.Once
	other   func()
	advance error // returned by AdvanceCalendarRequest instead of forwarding
	getErr  error // returned by GetCalendarRequest once other has run
	fired   atomic.Bool
}

func (b *beaten) run() {
	b.once.Do(func() { b.other(); b.fired.Store(true) })
}

func (b *beaten) ClaimCalendarRequest(ctx context.Context, row store.CalendarRow, capLimit int) error {
	if b.onClaim {
		b.run()
	}
	return b.Store.ClaimCalendarRequest(ctx, row, capLimit)
}

func (b *beaten) AdvanceCalendarRequest(ctx context.Context, id, from, to, eventID string, now time.Time) (store.CalendarRow, error) {
	if !b.onClaim {
		b.run()
	}
	if b.advance != nil {
		return store.CalendarRow{}, b.advance
	}
	return b.Store.AdvanceCalendarRequest(ctx, id, from, to, eventID, now)
}

func (b *beaten) GetCalendarRequest(ctx context.Context, id string) (store.CalendarRow, error) {
	if b.getErr != nil && b.fired.Load() {
		return store.CalendarRow{}, b.getErr
	}
	return b.Store.GetCalendarRequest(ctx, id)
}

// lostTo returns a copy of the rig's service whose store is b.
func lostTo(r *rig, b *beaten) *inviteflow.Service {
	slow := *r.svc
	b.Store = r.svc.Store
	slow.Store = b
	return &slow
}

// otherFinishes runs the whole request on an unwrapped copy of the service.
func otherFinishes(t *testing.T, r *rig, id string) func() {
	plain := *r.svc
	return func() {
		if out, err := plain.Status(ctx, "pat", id); err != nil || out.Status != store.CalendarApplied {
			t.Errorf("the other call: %+v, %v", out, err)
		}
	}
}

// otherClaims is a call in flight: it writes the claim (claimOnly, ahead of
// the loser's claim) or moves the loser's claimed row to dispatching.
func otherClaims(t *testing.T, r *rig, id string, claimOnly bool) func() {
	return func() {
		if claimOnly {
			pl := r.payload(id)
			row := store.CalendarRow{RequestID: id, Owner: "pat", AccountID: r.acct.ID, Operation: pl.Operation, Created: r.clk.Now(), DedupeKey: id}
			if err := r.st.ClaimCalendarRequest(ctx, row, r.acct.HourlyCap); err != nil {
				t.Errorf("the other call's claim: %v", err)
			}
			return
		}
		if _, err := r.st.AdvanceCalendarRequest(ctx, id, store.CalendarClaimed, store.CalendarDispatching, "", r.clk.Now()); err != nil {
			t.Errorf("the other call's advance: %v", err)
		}
	}
}

func TestLostRaceToAFinishedChangeReportsItsOutcome(t *testing.T) {
	for _, onClaim := range []bool{true, false} {
		r := newRig(t, true)
		id := r.approved(r.create("Kickoff", "me@example.com", "bob@other.example"))
		b := &beaten{onClaim: onClaim, other: otherFinishes(t, r, id)}
		out, err := lostTo(r, b).Status(ctx, "pat", id)
		if err != nil || out.Status != store.CalendarApplied {
			t.Fatalf("onClaim=%v: the losing call: %+v, %v, want the winner's applied", onClaim, out, err)
		}
		if r.events() != 1 {
			t.Fatalf("onClaim=%v: %d events, want 1", onClaim, r.events())
		}
	}
}

func TestLostRaceToAChangeInFlightIsAlreadyClaimed(t *testing.T) {
	for _, onClaim := range []bool{true, false} {
		r := newRig(t, true)
		id := r.approved(r.create("Kickoff", "me@example.com", "bob@other.example"))
		other := otherClaims(t, r, id, onClaim)
		wantState := store.CalendarDispatching
		if onClaim {
			wantState = store.CalendarClaimed
		}
		b := &beaten{onClaim: onClaim, other: other}
		out, err := lostTo(r, b).Status(ctx, "pat", id)
		if err != nil || out.Status != inviteflow.StatusAlreadyClaimed || out.State != wantState {
			t.Fatalf("onClaim=%v: the losing call: %+v, %v, want already_claimed in %s", onClaim, out, err, wantState)
		}
		if r.events() != 0 {
			t.Fatalf("onClaim=%v: the loser wrote %d events, want 0", onClaim, r.events())
		}
	}
}

func TestLostRaceToAChangeWhoseRowCannotBeReadStillReportsAlreadyClaimed(t *testing.T) {
	// At the claim the loser reports the conflict without a state; after the
	// claim an unreadable ledger is an error, since nothing says who won.
	r := newRig(t, true)
	id := r.approved(r.create("Kickoff", "me@example.com", "bob@other.example"))
	b := &beaten{onClaim: true, other: otherClaims(t, r, id, true), getErr: errors.New("ledger offline")}
	out, err := lostTo(r, b).Status(ctx, "pat", id)
	if err != nil || out.Status != inviteflow.StatusAlreadyClaimed || out.State != "" {
		t.Fatalf("at the claim: %+v, %v", out, err)
	}

	r = newRig(t, true)
	id = r.approved(r.create("Kickoff", "me@example.com", "bob@other.example"))
	b = &beaten{other: otherClaims(t, r, id, false), getErr: errors.New("ledger offline")}
	if _, err := lostTo(r, b).Status(ctx, "pat", id); err == nil || !strings.Contains(err.Error(), "read the calendar ledger") {
		t.Fatalf("after the claim: err = %v, want could not read the calendar ledger", err)
	}
}

func TestAnAdvanceFailureOtherThanAConflictIsInternal(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.create("Kickoff", "me@example.com", "bob@other.example"))
	b := &beaten{other: func() {}, advance: errors.New("ledger offline")}
	if _, err := lostTo(r, b).Status(ctx, "pat", id); err == nil || !strings.Contains(err.Error(), "update the calendar ledger") {
		t.Fatalf("err = %v, want could not update the calendar ledger", err)
	}
	if r.events() != 0 {
		t.Fatalf("%d events written, want 0", r.events())
	}
}
