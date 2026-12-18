package sendflow_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// settleWithin is how soon after approval the issue (#216) expects a
// Microsoft send to settle on a typical Exchange tenant.
const settleWithin = 20 * time.Second

// sleepOnClock makes the rig's Service wait on the test clock and returns the
// total it waited.
func (r *rig) sleepOnClock() *time.Duration {
	var slept time.Duration
	r.svc.Sleep = func(_ context.Context, d time.Duration) error {
		slept += d
		r.clk.Advance(d)
		return nil
	}
	return &slept
}

// The Sent copy is filed a few seconds after Exchange accepts the send, so the
// look made straight away misses it. A status call a few seconds later must
// look again rather than wait out the reconcile gap.
func TestNativeStatusLooksAgainSecondsAfterAMiss(t *testing.T) {
	r, nat, _ := newNativeRig(t, true)
	nat.HideNext = []int{1}
	id := r.approved(r.draft("ann@example.com", "s", "b"))
	if out := r.status(id); out.Status != store.SendSubmitted || out.ReconcileAttempts != 1 {
		t.Fatalf("first call: %+v", out)
	}
	r.clk.Advance(10 * time.Second)
	if out := r.status(id); out.Status != store.SendSent || out.ReconcileAttempts != 2 {
		t.Fatalf("10 seconds later the second look must be due and find the copy: %+v", out)
	}
}

// #216: the approval event runs Execute, which must keep looking for a few
// seconds instead of leaving the request submitted until the sweeper's next
// tick.
func TestEventSettlesAMicrosoftSendSecondsAfterTheSentCopyAppears(t *testing.T) {
	r, nat, _ := newNativeRig(t, true)
	slept := r.sleepOnClock()
	nat.HideNext = []int{1}
	id := r.approved(r.draft("ann@example.com", "s", "b"))
	out := r.execute(id)
	if out.Status != store.SendSent || out.ReconcileAttempts != 2 {
		t.Fatalf("the event must settle the send once the copy is there: %+v", out)
	}
	if *slept == 0 || *slept > settleWithin {
		t.Fatalf("settled after waiting %s, want within %s", *slept, settleWithin)
	}
	if _, issue := nat.counts(); issue != 1 {
		t.Fatalf("issue = %d, want 1", issue)
	}
}

func TestEventSettlesEachMessageOfAMicrosoftBatch(t *testing.T) {
	r, nat, _ := newNativeRig(t, true)
	slept := r.sleepOnClock()
	nat.HideNext = []int{1, 2}
	b := r.batch(r.draft("a@example.com", "one", "b"), r.draft("b@example.com", "two", "b"))
	r.ap.ApproveBatch(b.RequestID)
	out := r.execute(b.RequestID)
	if out.Status != "done" || len(out.Items) != 2 {
		t.Fatalf("both messages must settle in the event: %+v", out)
	}
	for _, it := range out.Items {
		if it.Status != store.SendSent {
			t.Errorf("item %+v", it)
		}
	}
	if *slept > settleWithin {
		t.Fatalf("settled after waiting %s, want within %s", *slept, settleWithin)
	}
}

// A copy that does not appear leaves the event after a few quick looks; the
// approval sweeper and the staged-send sweep carry on from there, and a
// re-drive minutes later looks once without waiting.
func TestEventQuickLooksAreBounded(t *testing.T) {
	r, nat, _ := newNativeRig(t, true)
	slept := r.sleepOnClock()
	nat.HideNext = []int{100}
	id := r.approved(r.draft("ann@example.com", "s", "b"))
	out := r.execute(id)
	if out.Status != store.SendSubmitted {
		t.Fatalf("a copy that never appears stays submitted: %+v", out)
	}
	if *slept > sendflow.QuickLookBudget {
		t.Fatalf("the event waited %s, more than its %s budget", *slept, sendflow.QuickLookBudget)
	}
	first := r.row(id).ReconcileAttempts
	if first < 2 || first >= sendflow.MaxInlineReconcile {
		t.Fatalf("attempts after the event = %d", first)
	}

	*slept = 0
	r.clk.Advance(3 * time.Minute)
	r.execute(id)
	if *slept != 0 {
		t.Fatalf("a re-drive minutes later must not wait: waited %s", *slept)
	}
	if got := r.row(id).ReconcileAttempts; got != first+1 {
		t.Fatalf("attempts = %d, want %d: one due look", got, first+1)
	}
}

// A slow provider can use up the event's time on the first pass over a batch.
// Quick looks must then stop by the clock, not by when a look is due, so the
// invocation stays inside the Lambda timeout and sends no more than before.
func TestEventQuickLooksStopByTheClock(t *testing.T) {
	r, nat, _ := newNativeRig(t, true)
	r.sleepOnClock()
	nat.OnIssue = func(string) { r.clk.Advance(5 * time.Second) }
	nat.HideNext = []int{1, 1, 1, 1, 1, 1}
	var drafts []string
	for i := range 6 {
		drafts = append(drafts, r.draft(fmt.Sprintf("p%d@example.com", i), "s", "b"))
	}
	b := r.batch(drafts...)
	r.ap.ApproveBatch(b.RequestID)
	begin := r.clk.Now()
	r.execute(b.RequestID)
	if took := r.clk.Now().Sub(begin); took > 25*time.Second {
		t.Fatalf("the event ran %s, past the 25 s duration alarm", took)
	}
	if _, issue := nat.counts(); issue != 4 {
		t.Fatalf("issued %d, want the 4 the first pass had time for", issue)
	}
}

// A quick look only looks: an item left queued by the batch budget waits for
// the next call, it is never sent from the quick-look loop.
func TestEventQuickLooksNeverDispatch(t *testing.T) {
	r, nat, _ := newNativeRig(t, true)
	r.sleepOnClock()
	r.svc.BatchBudget = 4 * time.Second
	nat.OnIssue = func(string) { r.clk.Advance(5 * time.Second) }
	nat.HideNext = []int{1}
	b := r.batch(r.draft("a@example.com", "one", "b"), r.draft("b@example.com", "two", "b"))
	r.ap.ApproveBatch(b.RequestID)
	out := r.execute(b.RequestID)
	if _, issue := nat.counts(); issue != 1 {
		t.Fatalf("issued %d, want 1: the queued item must wait", issue)
	}
	first := out.Items[0]
	if first.Status != store.SendSent {
		t.Fatalf("the quick look must still settle the first item: %+v", out)
	}
	if out.Items[1].Status != sendflow.StatusQueued {
		t.Fatalf("the second item stays queued: %+v", out.Items[1])
	}
}
