package sendflow_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// permutations returns every ordering of steps.
func permutations(steps []string) [][]string {
	if len(steps) <= 1 {
		return [][]string{append([]string(nil), steps...)}
	}
	var out [][]string
	for i := range steps {
		rest := append(append([]string(nil), steps[:i]...), steps[i+1:]...)
		for _, p := range permutations(rest) {
			out = append(out, append([]string{steps[i]}, p...))
		}
	}
	return out
}

// TestSendOnApprovalFinalStateIsOrderIndependent runs every ordering of the
// owner approving the enable and the send and of each one's event arriving,
// then the sweeper's ticks. However they interleave, the approved message
// leaves exactly once (or, with live sending off, never), sending ends up on,
// and no step reports an error.
func TestSendOnApprovalFinalStateIsOrderIndependent(t *testing.T) {
	steps := []string{"approve-enable", "approve-send", "event-send", "event-enable"}
	for _, live := range []bool{true, false} {
		for _, order := range permutations(steps) {
			name := fmt.Sprintf("live=%v/%s", live, strings.Join(order, ","))
			t.Run(name, func(t *testing.T) {
				r := newRig(t, live)
				sendID, enableID := r.sendBehindEnable(false)
				for _, step := range order {
					var err error
					switch step {
					case "approve-enable":
						r.ap.Approve(enableID)
					case "approve-send":
						r.ap.Approve(sendID)
					case "event-send":
						_, err = r.svc.Execute(ctx, sendID)
					case "event-enable":
						_, err = r.svc.Execute(ctx, enableID)
					}
					if err != nil {
						t.Fatalf("%s: %v", step, err)
					}
				}
				for range 2 { // the sweeper's backstop ticks, and a duplicate event
					r.execute(sendID)
					r.execute(enableID)
				}
				want, wantN := store.SendSent, 1
				if !live {
					want, wantN = store.SendWouldSend, 0
				}
				if row, err := r.st.GetSend(ctx, sendID); err != nil || row.State != want {
					t.Fatalf("row = %+v, %v; want %s", row, err, want)
				}
				if n := len(r.prov.SentMessages()); n != wantN {
					t.Fatalf("%d messages sent, want %d", n, wantN)
				}
				if !r.account().SendEnabled {
					t.Fatal("the approved enable was not applied")
				}
				if n, _ := r.st.HourlyCount(ctx, r.acct.ID, r.clk.Now()); n != 1 {
					t.Errorf("hourly count = %d, want 1", n)
				}
			})
		}
	}
}

// Three executors for one approved send behind an approved enable (the
// approver's event, Lambda's redelivery of it and the sweeper), on both ids at
// once, send it exactly once.
func TestConcurrentExecutorsAcrossEnableAndSendSendOnce(t *testing.T) {
	for round := range 8 {
		r := newRig(t, true)
		sendID, enableID := r.sendBehindEnable(true)
		r.ap.Approve(enableID)
		var wg sync.WaitGroup
		for i, id := range []string{sendID, enableID, sendID, enableID, sendID} {
			svc := *r.svc
			svc.WorkerID = fmt.Sprintf("w_%d", i)
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := svc.Execute(ctx, id); err != nil {
					t.Errorf("round %d, %s: %v", round, id, err)
				}
			}()
		}
		wg.Wait()
		r.execute(sendID) // settle whatever a lost race left waiting
		if n := len(r.prov.SentMessages()); n != 1 {
			t.Fatalf("round %d: %d messages sent, want exactly 1", round, n)
		}
	}
}

// An enable runs every send that waited on it, and each send's failure stays
// that send's: a send whose receipt is bad is not the enable's error, and it
// does not stop the good send beside it.
func TestEnableEventAttributesEachWaitingSendsFailureToThatSend(t *testing.T) {
	r := newRig(t, true)
	good := r.request(r.draft("a@example.com", "good", "b")).RequestID
	bad := r.request(r.draft("b@example.com", "bad", "b")).RequestID
	a := r.offAccount()
	en, err := r.svc.RequestEnable(ctx, a, a.Address)
	if err != nil {
		t.Fatal(err)
	}
	r.ap.Approve(good)
	rc := r.ap.Approve(bad)
	rc.Body.PayloadSHA256 = strings.Repeat("0", 64)
	r.ap.Tamper(bad, rc)
	r.ap.Approve(en.RequestID)
	out, err := r.svc.Execute(ctx, en.RequestID)
	if err != nil || out.Status != "enabled" || out.RequestID != en.RequestID {
		t.Fatalf("enable: %+v, %v; a send's failure is not the enable's", out, err)
	}
	if row, err := r.st.GetSend(ctx, good); err != nil || row.State != store.SendSent {
		t.Fatalf("good send: %+v, %v", row, err)
	}
	_, err = r.svc.Execute(ctx, bad)
	var se *sendflow.Error
	if !errors.As(err, &se) || se.Code != sendflow.CodeReceipt {
		t.Fatalf("the bad send's own execution reports its receipt: %v", err)
	}
	if n := len(r.prov.SentMessages()); n != 1 {
		t.Fatalf("%d sent, want only the good one", n)
	}
}

// An enable cancelled by Disable reports denied, not pending, to its own event.
func TestDisabledEnableReportsDenied(t *testing.T) {
	r := newRig(t, true)
	a := r.offAccount()
	en, _ := r.svc.RequestEnable(ctx, a, a.Address)
	r.ap.Approve(en.RequestID)
	if err := r.svc.Disable(ctx, a); err != nil {
		t.Fatal(err)
	}
	out, err := r.svc.Execute(ctx, en.RequestID)
	if err != nil || out.Status != store.ApprovalDenied || r.account().SendEnabled {
		t.Fatalf("out = %+v, %v, enabled %v", out, err, r.account().SendEnabled)
	}
}

// ---- a claimed send that a block stopped ----

// heldClaim leaves an approved send claimed and consumed by a worker that
// died, its lease lapsed, the way a crash or a block after the consume does.
func (r *rig) heldClaim() string {
	r.t.Helper()
	id := r.approved(r.draft("a@example.com", "s", "b"))
	r.claimedBy(id, "w_dead", time.Second)
	if _, err := r.ap.Consume(ctx, id, id); err != nil {
		r.t.Fatal(err)
	}
	r.clk.Advance(2 * time.Second)
	return id
}

func TestSendDisabledMidFlightEndsTheClaimAndNeverSendsLater(t *testing.T) {
	r := newRig(t, true)
	id := r.heldClaim()
	if err := r.svc.Disable(ctx, r.account()); err != nil {
		t.Fatal(err)
	}
	if out := r.execute(id); out.Status != store.SendFailed {
		t.Fatalf("a send whose account was switched off must end: %+v", out)
	}
	// Sending comes back on (a later approved enable); the old send stays ended.
	if err := r.st.UpdateAccount(ctx, "pat", r.acct.ID, store.AccountPatch{SendEnabled: store.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	r.execute(id)
	if n := len(r.prov.SentMessages()); n != 0 {
		t.Fatalf("%d sent after the owner switched sending off", n)
	}
	if n, _ := r.st.HourlyCount(ctx, r.acct.ID, r.clk.Now()); n != 0 {
		t.Errorf("the ended send kept its cap slot: %d", n)
	}
}

func TestKillSwitchHeldClaimIsNeverDeliveredPastTheWindow(t *testing.T) {
	cases := []struct {
		name     string
		liftAt   time.Duration
		wantSent int
	}{
		{"lifted inside the window resumes", time.Minute, 1},
		{"lifted after the window ends unsent", sendflow.ResumeWindow + time.Minute, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, true)
			id := r.heldClaim()
			if err := r.st.SetKillSwitch(ctx, true, "testing", r.clk.Now()); err != nil {
				t.Fatal(err)
			}
			if out := r.execute(id); out.Status != sendflow.StatusBlocked || out.State != store.SendClaimed {
				t.Fatalf("while the switch is on: %+v", out)
			}
			r.clk.Advance(tc.liftAt)
			if err := r.st.SetKillSwitch(ctx, false, "", r.clk.Now()); err != nil {
				t.Fatal(err)
			}
			r.execute(id)
			r.execute(id)
			if n := len(r.prov.SentMessages()); n != tc.wantSent {
				t.Fatalf("%d sent, want %d", n, tc.wantSent)
			}
		})
	}
}

// The kill switch flipped after the consume but before the provider call is
// read fresh, and so is the account: the send is held, not delivered.
func TestBlocksAreReadFreshBeforeTheProviderCall(t *testing.T) {
	r := newRig(t, true)
	id := r.heldClaim()
	r.ap.OnConsume = func() {
		_ = r.st.UpdateAccount(ctx, "pat", r.acct.ID, store.AccountPatch{SendEnabled: store.Ptr(false)})
	}
	if out := r.execute(id); out.Status != store.SendFailed {
		t.Fatalf("sending switched off during the consume: %+v", out)
	}
	if n := len(r.prov.SentMessages()); n != 0 {
		t.Fatalf("%d sent", n)
	}
}
