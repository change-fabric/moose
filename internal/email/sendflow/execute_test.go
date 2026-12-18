package sendflow_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

func (r *rig) execute(id string) sendflow.StatusOut {
	r.t.Helper()
	out, err := r.svc.Execute(ctx, id)
	if err != nil {
		r.t.Fatalf("Execute(%s): %v", id, err)
	}
	return out
}

// claimedBy seeds the ledger as a worker that died after claiming: the row is
// claimed and leased to owner until ttl from now.
func (r *rig) claimedBy(id, owner string, ttl time.Duration) {
	r.t.Helper()
	row := store.SendRow{RequestID: id, Owner: "pat", AccountID: r.acct.ID, Created: r.clk.Now(), LeaseOwner: owner, LeaseExpires: r.clk.Now().Add(ttl)}
	if err := r.st.ClaimSend(ctx, row, r.acct.HourlyCap); err != nil {
		r.t.Fatal(err)
	}
}

func TestEventSendIdempotent(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	if out := r.execute(id); out.Status != store.SendSent {
		t.Fatalf("first event: %+v", out)
	}
	for range 3 { // a duplicate event, a sweeper tick, a status call
		r.execute(id)
	}
	r.status(id)
	if n := len(r.prov.SentMessages()); n != 1 {
		t.Fatalf("%d messages sent, want 1", n)
	}
	if n, _ := r.st.HourlyCount(ctx, r.acct.ID, r.clk.Now()); n != 1 {
		t.Errorf("hourly count = %d, want 1", n)
	}
}

func TestEventSendRunsSnapshotChecks(t *testing.T) {
	r := newRig(t, true)
	id := r.draft("ann@example.com", "Plans", "approved body")
	approvedRaw, _ := r.prov.GetDraftRaw(ctx, id)
	reqID := r.approved(id)
	edited, _ := mailmsg.Build(mailmsg.Message{From: r.acct.Address, To: []string{"evil@example.net"}, Subject: "Changed", Body: "different"}, r.clk.Now())
	r.prov.SetDraftRaw(id, edited)
	if out := r.execute(reqID); out.Status != store.SendSent {
		t.Fatalf("status = %+v", out)
	}
	sent := r.prov.SentMessages()
	if len(sent) != 1 || string(sent[0].Raw) != string(approvedRaw) {
		t.Fatalf("the event must send the sealed snapshot, not the edited draft (sent %d)", len(sent))
	}
}

func TestEventForAnUnapprovedSendWaitsAndForAMissingOneDoesNothing(t *testing.T) {
	r := newRig(t, true)
	it := r.request(r.draft("a@example.com", "s", "b"))
	if out := r.execute(it.RequestID); out.Status != sendflow.StatusPending || len(r.prov.SentMessages()) != 0 {
		t.Fatalf("unapproved: %+v", out)
	}
	if out, err := r.svc.Execute(ctx, "no-such-request"); err != nil || out.Status != "" {
		t.Fatalf("missing request: %+v, %v", out, err)
	}
}

func TestEventWithATamperedReceiptReportsReceiptInvalid(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	rc := r.ap.Receipt(id)
	rc.Body.PayloadSHA256 = "0000"
	r.ap.Tamper(id, rc)
	_, err := r.svc.Execute(ctx, id)
	var se *sendflow.Error
	if !errors.As(err, &se) || se.Code != sendflow.CodeReceipt || len(r.prov.SentMessages()) != 0 {
		t.Fatalf("err = %v, sent %d", err, len(r.prov.SentMessages()))
	}
}

// ---- the lease ----

func TestLiveLeaseNotStolen(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	r.claimedBy(id, "w_other", sendflow.DefaultLeaseTTL)
	r.clk.Advance(sendflow.DefaultLeaseTTL - time.Second)
	out := r.execute(id)
	if out.Status != sendflow.StatusAlreadyClaimed || len(r.prov.SentMessages()) != 0 {
		t.Fatalf("a live lease must not be stolen: %+v, sent %d", out, len(r.prov.SentMessages()))
	}
	if row, _ := r.st.GetSend(ctx, id); row.LeaseOwner != "w_other" || row.State != store.SendClaimed {
		t.Fatalf("row = %+v, want still leased to w_other", row)
	}
}

func TestLeaseDiesBeforeDispatchRetriedOnce(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	r.claimedBy(id, "w_dead", sendflow.DefaultLeaseTTL)
	r.clk.Advance(sendflow.DefaultLeaseTTL + time.Second)
	if out := r.execute(id); out.Status != store.SendSent {
		t.Fatalf("a stale lease with no dispatch_started is retried: %+v", out)
	}
	r.execute(id)
	r.execute(id)
	if n := len(r.prov.SentMessages()); n != 1 {
		t.Fatalf("%d messages sent, want exactly 1", n)
	}
	if n, _ := r.st.HourlyCount(ctx, r.acct.ID, r.clk.Now()); n != 1 {
		t.Errorf("the retry took a second cap slot: %d", n)
	}
}

func TestLeaseDiesAfterDispatchStartedGoesUnknownNeverResent(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	r.claimedBy(id, "w_dead", sendflow.DefaultLeaseTTL)
	row, err := r.st.AdvanceSend(ctx, id, store.SendClaimed, store.SendDispatching, "", r.clk.Now())
	if err != nil || row.DispatchStarted.IsZero() {
		t.Fatalf("dispatching must write the dispatch_started marker: %+v, %v", row, err)
	}
	r.clk.Advance(sendflow.DefaultLeaseTTL + sendflow.DefaultStaleAfter)
	for range 3 {
		if out := r.execute(id); out.Status != store.SendUnknown {
			t.Fatalf("a dead worker after dispatch_started is unknown: %+v", out)
		}
	}
	if len(r.prov.SentMessages()) != 0 {
		t.Fatal("a send that may have gone out was sent again")
	}
}

// A 5xx answer to a send does not say whether the message went out, so it must
// end unknown: calling it failed would invite a duplicate.
func TestAServerErrorOnSendIsUnknownNotFailed(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	r.prov.SendErr = fmt.Errorf("%w: HTTP 502", provider.ErrUnavailable)
	if out := r.execute(id); out.Status != store.SendUnknown {
		t.Fatalf("after a 502 on send: %+v, want unknown", out)
	}
}

func TestTwoWorkersRaceExactlyOneSends(t *testing.T) {
	for round := range 8 {
		r := newRig(t, true)
		id := r.approved(r.draft("a@example.com", "s", "b"))
		other := *r.svc
		r.svc.WorkerID, other.WorkerID = "w_a", "w_b"
		var wg sync.WaitGroup
		for _, svc := range []*sendflow.Service{r.svc, &other} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := svc.Execute(ctx, id); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			}()
		}
		wg.Wait()
		if n := len(r.prov.SentMessages()); n != 1 {
			t.Fatalf("round %d: %d messages sent, want exactly 1", round, n)
		}
	}
}

// ---- enable and send in either order ----

// pendingSendBehindEnable leaves an approved-or-not send on an account whose
// sending was then switched off, with the enable requested.
func (r *rig) sendBehindEnable(approveSend bool) (sendID, enableID string) {
	r.t.Helper()
	it := r.request(r.draft("a@example.com", "s", "b"))
	if approveSend {
		r.ap.Approve(it.RequestID)
	}
	a := r.offAccount()
	en, err := r.svc.RequestEnable(ctx, a, a.Address)
	if err != nil {
		r.t.Fatal(err)
	}
	return it.RequestID, en.RequestID
}

func TestSendEventBeforeEnableApprovedStaysPending(t *testing.T) {
	r := newRig(t, true)
	sendID, enableID := r.sendBehindEnable(true)
	out := r.execute(sendID)
	if out.Status != sendflow.StatusPending || len(r.prov.SentMessages()) != 0 {
		t.Fatalf("status = %+v, sent %d; the send waits for the enable", out, len(r.prov.SentMessages()))
	}
	if _, err := r.st.GetSend(ctx, sendID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a waiting send must not claim: %v", err)
	}
	rows, _ := r.st.ListOutbox(ctx)
	var waiting bool
	for _, row := range rows {
		waiting = waiting || row.RequestID == sendID && row.Reason == sendflow.ReasonWaitingForEnable
	}
	if !waiting {
		t.Errorf("the page must be told waiting_for_enable: %+v", rows)
	}
	// The enable's own event is a no-op until it is approved.
	if out := r.execute(enableID); out.Status != sendflow.StatusPending || r.account().SendEnabled {
		t.Fatalf("unapproved enable: %+v", out)
	}
}

func TestSendThenEnableOrderSends(t *testing.T) {
	r := newRig(t, true)
	sendID, enableID := r.sendBehindEnable(true)
	r.execute(sendID) // the send's event arrives first and waits
	r.ap.Approve(enableID)
	if out := r.execute(sendID); out.Status != store.SendSent { // its retry applies the enable first
		t.Fatalf("status = %+v", out)
	}
	if !r.account().SendEnabled || len(r.prov.SentMessages()) != 1 {
		t.Fatalf("enabled %v, sent %d", r.account().SendEnabled, len(r.prov.SentMessages()))
	}
}

func TestEnableThenSendOrderSends(t *testing.T) {
	r := newRig(t, true)
	sendID, enableID := r.sendBehindEnable(false)
	r.ap.Approve(enableID)
	if out := r.execute(enableID); out.Status != "enabled" || !r.account().SendEnabled {
		t.Fatalf("enable: %+v", out)
	}
	if len(r.prov.SentMessages()) != 0 {
		t.Fatal("nothing was approved to send yet")
	}
	r.ap.Approve(sendID)
	if out := r.execute(sendID); out.Status != store.SendSent || len(r.prov.SentMessages()) != 1 {
		t.Fatalf("send: %+v", out)
	}
}

func TestEnableEventSendsTheApprovedSendsThatWaited(t *testing.T) {
	r := newRig(t, true)
	sendID, enableID := r.sendBehindEnable(true)
	r.execute(sendID)
	r.ap.Approve(enableID)
	r.execute(enableID) // the enable event scans for approved sends of the account
	if n := len(r.prov.SentMessages()); n != 1 {
		t.Fatalf("%d messages sent, want the waiting one", n)
	}
	if row, err := r.st.GetSend(ctx, sendID); err != nil || row.State != store.SendSent {
		t.Fatalf("row = %+v, %v", row, err)
	}
}

// The approver reads the reason moose-email reports; the two strings are one
// contract (a test elsewhere holds the approver's side to the same literal).
func TestWaitingForEnableReasonIsTheContractString(t *testing.T) {
	if sendflow.ReasonWaitingForEnable != "waiting_for_enable" {
		t.Fatalf("ReasonWaitingForEnable = %q", sendflow.ReasonWaitingForEnable)
	}
}

// ---- error attribution across several enables of one account ----

// twoEnables leaves an older enable approved whose receipt then lapsed and a
// newer enable for the same account, still waiting for its passkey.
func (r *rig) twoEnables() (older, newer string) {
	r.t.Helper()
	a := r.offAccount()
	en1, err := r.svc.RequestEnable(ctx, a, a.Address)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ap.Approve(en1.RequestID)
	r.clk.Advance(time.Hour) // the older receipt lapses; a new request window opens
	en2, err := r.svc.RequestEnable(ctx, a, a.Address)
	if err != nil || en2.RequestID == en1.RequestID {
		r.t.Fatalf("second enable: %+v, %v", en2, err)
	}
	return en1.RequestID, en2.RequestID
}

func TestALapsedOlderEnableIsNotTheNewerEnablesError(t *testing.T) {
	r := newRig(t, true)
	older, newer := r.twoEnables()
	out, err := r.svc.Execute(ctx, newer)
	if err != nil || out.Status != sendflow.StatusPending || out.RequestID != newer {
		t.Fatalf("the newer, unapproved enable: %+v, %v; want pending with no error", out, err)
	}
	_, err = r.svc.Execute(ctx, older)
	var se *sendflow.Error
	if !errors.As(err, &se) || se.Code != sendflow.CodeReceipt {
		t.Fatalf("the older enable's own execution must report its lapsed receipt: %v", err)
	}
	r.ap.Approve(newer)
	if out := r.execute(newer); out.Status != "enabled" || !r.account().SendEnabled {
		t.Fatalf("the newer enable, once approved, applies despite the lapsed older one: %+v", out)
	}
}
