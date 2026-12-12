package approvalsweep_test

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approvalsweep"
	apstore "github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/calendar/inviteflow"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/sendflow/flowtest"
)

var ctx = context.Background()

type rig struct {
	t      *testing.T
	st     store.Store
	ap     *flowtest.Approver
	invite *inviteflow.Service
	send   *sendflow.Service
	sw     *approvalsweep.Sweeper
	acct   store.Account
	now    time.Time
}

func (r *rig) clock() time.Time { return r.now }

// newRig wires the sweeper the way the Lambda does: the real invite and send
// services over one store and one approver, with no providers.
func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC()
	ap := flowtest.New()
	acct := store.Account{Owner: "owner", ID: "acc_one", Provider: store.ProviderGoogle, ProviderUID: "me@example.com", Address: "me@example.com",
		Nickname: "Me", Status: store.StatusOK, SendEnabled: true, HourlyCap: 10, Created: now, Updated: now,
		Services: map[string]store.ServiceGrant{store.ServiceCalendar: {Scopes: []string{
			"https://www.googleapis.com/auth/calendar.events", "https://www.googleapis.com/auth/calendar.readonly"}, GrantedAt: now}}}
	if err := st.CreateAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := &rig{t: t, st: st, ap: ap, acct: acct, now: now}
	ap.Now = r.clock
	r.invite = &inviteflow.Service{Store: st, Approver: ap, ReceiptKey: ap.PublicKeyPEM(), RPID: flowtest.RPID, Log: log, Now: r.clock}
	r.send = &sendflow.Service{Store: st, Approver: ap, ReceiptKey: ap.PublicKeyPEM(), RPID: flowtest.RPID, Log: log, Now: r.clock}
	r.sw = approvalsweep.New(st, r.invite, r.send, log)
	return r
}

func (r *rig) account() store.Account {
	a, err := r.st.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

func (r *rig) sweep() approvalsweep.Report {
	rep, err := r.sw.Sweep(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return rep
}

func (r *rig) marked() int {
	ids, err := r.st.ListApprovalSweep(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return len(ids)
}

func (r *rig) audits(tool, detail string) int {
	evs, err := r.st.ListAudit(ctx, r.acct.Owner, time.Time{}, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Tool == tool && e.Detail == detail {
			n++
		}
	}
	return n
}

func (r *rig) requestInvites() string {
	res, err := r.invite.RequestEnable(ctx, r.account(), r.acct.Address)
	if err != nil {
		r.t.Fatal(err)
	}
	return res.RequestID
}

func (r *rig) proposeTrust(addrs ...string) string {
	p, err := r.send.ProposeTrust(ctx, r.account(), addrs)
	if err != nil || p.RequestID == "" {
		r.t.Fatalf("ProposeTrust = %+v, %v", p, err)
	}
	return p.RequestID
}

// #125: the owner approves an invite enable and no agent calls back.
func TestAnApprovedInviteEnableAppliesWithNoCalendarCall(t *testing.T) {
	r := newRig(t)
	id := r.requestInvites()
	if rep := r.sweep(); rep.Waiting != 1 || r.account().InviteEnabled || r.marked() != 1 {
		t.Fatalf("before approval: %+v, enabled %v, marked %d", rep, r.account().InviteEnabled, r.marked())
	}
	r.ap.Approve(id)
	rep := r.sweep()
	if rep.Applied != 1 || rep.Settled != 1 || !r.account().InviteEnabled || r.marked() != 0 {
		t.Fatalf("after approval: %+v, enabled %v, marked %d", rep, r.account().InviteEnabled, r.marked())
	}
	if r.ap.Claimant(id) != id {
		t.Errorf("claimant = %q, want the request id, as the agent's call uses", r.ap.Claimant(id))
	}
}

// #126: the owner approves a trust batch and no agent asks for its status.
func TestAnApprovedTrustBatchAppliesWithNoStatusCall(t *testing.T) {
	r := newRig(t)
	id := r.proposeTrust("new@example.org")
	r.ap.Approve(id)
	rep := r.sweep()
	if rep.Applied != 1 || rep.Settled != 1 || r.marked() != 0 {
		t.Fatalf("sweep = %+v, marked %d", rep, r.marked())
	}
	c, err := r.st.GetContact(ctx, r.acct.ID, "new@example.org")
	if err != nil || c.Trust != store.TrustTrusted {
		t.Fatalf("contact = %+v, %v; want trusted", c, err)
	}
}

func TestDeniedRequestsCloseAndDropTheirMarkers(t *testing.T) {
	r := newRig(t)
	inv, trust := r.requestInvites(), r.proposeTrust("new@example.org")
	r.ap.Deny(inv)
	r.ap.Deny(trust)
	rep := r.sweep()
	if rep.Settled != 2 || rep.Applied != 0 || r.marked() != 0 || r.account().InviteEnabled {
		t.Fatalf("sweep = %+v, marked %d", rep, r.marked())
	}
	for _, id := range []string{inv, trust} {
		if ap, _ := r.st.GetApproval(ctx, id); ap.Status != store.ApprovalDenied {
			t.Errorf("%s status = %s, want denied", id, ap.Status)
		}
	}
}

func TestAMarkerWhoseApprovalIsGoneIsDropped(t *testing.T) {
	r := newRig(t)
	id := r.proposeTrust("new@example.org")
	r.ap.Approve(id)
	// The agent applied it first: the sweep only tidies up.
	if _, err := r.send.ContactsStatus(ctx, r.acct.Owner, id); err != nil {
		t.Fatal(err)
	}
	rep := r.sweep()
	if rep.Applied != 0 || rep.Settled != 1 || r.marked() != 0 {
		t.Fatalf("sweep = %+v, marked %d", rep, r.marked())
	}
}

// The agent and the sweeper both reach one approved invite enable: invites go
// on once and the audit says so once (#127).
func TestTheAgentAndTheSweeperRacingApplyOnce(t *testing.T) {
	r := newRig(t)
	id := r.requestInvites()
	r.ap.Approve(id)
	stale := r.account()
	if _, applied, err := r.invite.ApplyEnable(ctx, stale); err != nil || !applied {
		t.Fatalf("agent apply: %v %v", err, applied)
	}
	// The sweeper read the approval as claimed before the agent marked it consumed.
	if _, err := r.st.TransitionApproval(ctx, id, []string{store.ApprovalConsumed}, store.ApprovalApproved, false); err != nil {
		t.Fatal(err)
	}
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{InviteEnabled: store.Ptr(false)}); err != nil {
		t.Fatal(err)
	}
	rep := r.sweep()
	if rep.Errors != 0 || !r.account().InviteEnabled || r.marked() != 0 {
		t.Fatalf("sweep = %+v, enabled %v, marked %d", rep, r.account().InviteEnabled, r.marked())
	}
	if n := r.audits("calendar_account_enable_invites", "enabled"); n != 1 {
		t.Fatalf("%d enabled audit rows, want 1", n)
	}
}

// An invite enable for an account already on needs nothing: the request is
// closed and its marker dropped, with no approver call.
func TestAnEnableForAnAccountAlreadyOnIsClosed(t *testing.T) {
	r := newRig(t)
	id := r.requestInvites()
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{InviteEnabled: store.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	rep := r.sweep()
	if rep.Settled != 1 || r.marked() != 0 || r.ap.ConsumeCalls != 0 {
		t.Fatalf("sweep = %+v, marked %d, consumes %d", rep, r.marked(), r.ap.ConsumeCalls)
	}
	if ap, _ := r.st.GetApproval(ctx, id); ap.Status != store.ApprovalExpired {
		t.Errorf("status = %s, want expired", ap.Status)
	}
}

func TestADownApproverKeepsTheMarker(t *testing.T) {
	r := newRig(t)
	id := r.requestInvites()
	r.ap.Approve(id)
	r.ap.Down = true
	rep := r.sweep()
	if rep.Errors != 1 || r.marked() != 1 || r.account().InviteEnabled {
		t.Fatalf("down: %+v, marked %d", rep, r.marked())
	}
	r.ap.Down = false
	if rep = r.sweep(); rep.Applied != 1 || r.marked() != 0 {
		t.Fatalf("back: %+v, marked %d", rep, r.marked())
	}
}

func TestASweepInsideTheReserveStartsNothing(t *testing.T) {
	r := newRig(t)
	id := r.requestInvites()
	r.ap.Approve(id)
	short, cancel := context.WithTimeout(ctx, approvalsweep.Reserve-time.Second)
	defer cancel()
	rep, err := r.sw.Sweep(short)
	if err != nil || rep.Examined != 0 || r.marked() != 1 || r.account().InviteEnabled {
		t.Fatalf("sweep = %+v %v, marked %d", rep, err, r.marked())
	}
}

// An apply that wrote the account and stopped before marking the approval
// consumed leaves it claimed. The next sweep settles it rather than retrying
// it every tick.
func TestAnApplyInterruptedAfterTheAccountWriteIsSettled(t *testing.T) {
	r := newRig(t)
	id := r.requestInvites()
	r.ap.Approve(id)
	if _, err := r.st.TransitionApproval(ctx, id, []string{store.ApprovalPending}, store.ApprovalApproved, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ap.Consume(ctx, id, id); err != nil {
		t.Fatal(err)
	}
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{InviteEnabled: store.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	rep := r.sweep()
	if rep.Settled != 1 || rep.Errors != 0 || r.marked() != 0 {
		t.Fatalf("sweep = %+v, marked %d", rep, r.marked())
	}
	if ap, _ := r.st.GetApproval(ctx, id); ap.Status != store.ApprovalConsumed {
		t.Errorf("status = %s, want consumed", ap.Status)
	}
}

// The same interruption for a trust batch: the ledger row exists and the
// approval is still claimed. ContactsStatus finishes the bookkeeping.
func TestATrustBatchInterruptedAfterItsApplyIsSettled(t *testing.T) {
	r := newRig(t)
	id := r.proposeTrust("new@example.org")
	r.ap.Approve(id)
	if _, err := r.st.TransitionApproval(ctx, id, []string{store.ApprovalPending}, store.ApprovalApproved, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.ApplyContactBatch(ctx, store.ContactBatchRow{RequestID: id, Owner: r.acct.Owner, AccountID: r.acct.ID, Created: time.Now()}, []string{"new@example.org"}); err != nil {
		t.Fatal(err)
	}
	rep := r.sweep()
	if rep.Settled != 1 || rep.Errors != 0 || r.marked() != 0 {
		t.Fatalf("sweep = %+v, marked %d", rep, r.marked())
	}
	if ap, _ := r.st.GetApproval(ctx, id); ap.Status != store.ApprovalConsumed {
		t.Errorf("status = %s, want consumed", ap.Status)
	}
}

// #131: an approval the sweep reaches only after its receipt lapsed can never
// apply. One sweep closes it as expired and drops its marker; nothing retries
// it every tick for a day.
func TestAnApprovalWhoseReceiptLapsedIsClosedOnce(t *testing.T) {
	for _, kind := range []string{store.KindAccountInviteEnable, store.KindContactTrustBatch} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t)
			var id string
			if kind == store.KindAccountInviteEnable {
				id = r.requestInvites()
			} else {
				id = r.proposeTrust("new@example.org")
			}
			r.ap.Approve(id)
			r.now = r.now.Add(apstore.ReceiptLifetime + time.Minute)
			rep := r.sweep()
			if rep.Failed != 1 || rep.Errors != 0 || rep.Applied != 0 || rep.Settled != 1 || r.marked() != 0 {
				t.Fatalf("sweep = %+v, marked %d", rep, r.marked())
			}
			if ap, _ := r.st.GetApproval(ctx, id); ap.Status != store.ApprovalExpired {
				t.Errorf("status = %s, want expired", ap.Status)
			}
			if r.account().InviteEnabled {
				t.Error("a lapsed approval turned invites on")
			}
			if c, err := r.st.GetContact(ctx, r.acct.ID, "new@example.org"); err == nil && c.Trust == store.TrustTrusted {
				t.Error("a lapsed approval trusted the contact")
			}
			if rep = r.sweep(); rep.Examined != 0 {
				t.Errorf("second sweep = %+v, want nothing left", rep)
			}
		})
	}
}

// ApplyEnable looks at every invite request of the account, newest first, so
// sweeping an older request can meet a newer one's lapsed receipt. Only the
// request whose receipt failed is closed.
func TestALapsedReceiptClosesOnlyItsOwnRequest(t *testing.T) {
	r := newRig(t)
	older := r.requestInvites()
	r.now = r.now.Add(16 * time.Minute) // a new enable window: a second request
	newer := r.requestInvites()
	if older == newer || older > newer {
		t.Fatalf("requests %q, %q: want two, older sorting first", older, newer)
	}
	r.ap.Approve(newer)
	r.now = r.now.Add(apstore.ReceiptLifetime + time.Minute)
	rep := r.sweep()
	if rep.Failed != 1 {
		t.Fatalf("sweep = %+v, want the newer request failed", rep)
	}
	if ap, _ := r.st.GetApproval(ctx, newer); ap.Status != store.ApprovalExpired {
		t.Errorf("newer = %s, want expired", ap.Status)
	}
	if ap, _ := r.st.GetApproval(ctx, older); ap.Status != store.ApprovalPending {
		t.Errorf("older = %s, want pending: the newer request's receipt is not its own", ap.Status)
	}
	// Next tick the older one is settled on its own merits (it lapsed unapproved).
	r.sweep()
	if ap, _ := r.st.GetApproval(ctx, older); ap.Status != store.ApprovalExpired || r.marked() != 0 {
		t.Errorf("older after next sweep = %s, marked %d", ap.Status, r.marked())
	}
}
