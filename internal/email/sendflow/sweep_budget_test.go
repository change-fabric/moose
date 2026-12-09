package sendflow_test

import (
	"context"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// deadlineCtx reports a deadline on the rig's clock without ever expiring,
// so the store calls under it are not cut short by wall time.
type deadlineCtx struct {
	context.Context
	d time.Time
}

func (c deadlineCtx) Deadline() (time.Time, bool) { return c.d, true }

// slowApproval makes each sweep row take step of the rig's clock.
type slowApproval struct {
	store.Store
	r    *rig
	step time.Duration
}

func (s slowApproval) GetApproval(ctx context.Context, id string) (store.Approval, error) {
	s.r.clk.Advance(s.step)
	return s.Store.GetApproval(ctx, id)
}

// The sweep starts no row once less than the reserve remains before the
// deadline: the first row runs, the second is deferred and stays pending in
// the index for the next run.
func TestSweepSendsStopsStartingRowsNearTheDeadline(t *testing.T) {
	r := newRig(t, true)
	first := r.crashedSend("a@x.org")
	second := r.crashedSend("b@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.Store = slowApproval{Store: r.st, r: r, step: 40 * time.Second}
	dctx := deadlineCtx{Context: ctx, d: r.clk.Now().Add(sendflow.DefaultSweepReserve + 30*time.Second)}
	rep, err := r.svc.SweepSends(dctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Examined != 1 || rep.Recovered != 1 || rep.Deferred != 1 {
		t.Fatalf("report = %+v, want one recovered and one deferred", rep)
	}
	if r.row(first).PostSendPending {
		t.Fatal("the first row was not finished")
	}
	if !r.row(second).PostSendPending || !r.indexed(second) {
		t.Fatal("the deferred row did not stay pending in the index")
	}
	// The next run, with time to spare, finishes it.
	r.svc.Store = r.st
	if rep, err := r.svc.SweepSends(ctx); err != nil || rep.Recovered != 1 || rep.Deferred != 0 {
		t.Fatalf("next run = %+v %v", rep, err)
	}
}

func TestSweepSendsHonorsAConfiguredReserve(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.SweepReserve = 10 * time.Second
	rep, err := r.svc.SweepSends(deadlineCtx{Context: ctx, d: r.clk.Now().Add(30 * time.Second)})
	if err != nil || rep.Recovered != 1 || r.row(id).PostSendPending {
		t.Fatalf("report = %+v %v, want the row run inside a 10 s reserve", rep, err)
	}
}
