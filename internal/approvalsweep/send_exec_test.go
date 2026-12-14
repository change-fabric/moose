package approvalsweep_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approvalevent"
	"github.com/change-fabric/moose/internal/approvalsweep"
	"github.com/change-fabric/moose/internal/email/fake"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/sendflow/flowtest"
)

// viaEvent runs the executor the way the moose-email Lambda does for an
// approval event, and reports a receipt that cannot verify the way Run does.
type viaEvent struct{ svc *sendflow.Service }

func (v viaEvent) Run(ctx context.Context, id string) error {
	_, err := v.svc.Execute(ctx, id)
	var se *sendflow.Error
	if errors.As(err, &se) && se.Code == sendflow.CodeReceipt {
		return approvalevent.ErrReceiptInvalid
	}
	return err
}

type onePro struct{ p *fake.Provider }

func (o onePro) Provider(context.Context, store.Account) (provider.Provider, error) { return o.p, nil }

// An approved send whose invoke was dropped is sent by the sweeper alone, once,
// and a duplicate event or sweeper tick afterwards sends nothing more.
func TestInvokeLostSweeperSendsExactlyOnce(t *testing.T) {
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	seal, err := envelope.NewLocal(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	ap := flowtest.New()
	ap.Now = clock
	acct := store.Account{Owner: "pat", ID: "acc_one", Provider: store.ProviderGoogle, ProviderUID: "me@example.com", Address: "me@example.com",
		Nickname: "Me", Status: store.StatusOK, SendEnabled: true, HourlyCap: 10, Created: now, Updated: now}
	if err := st.CreateAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	prov := fake.New()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := &sendflow.Service{Store: st, Seal: seal, Approver: ap, Providers: onePro{prov}, ReceiptKey: ap.PublicKeyPEM(),
		RPID: flowtest.RPID, Live: true, Now: clock, Log: log}
	sweeper := approvalsweep.New(st, nil, svc, log).WithExecutor(viaEvent{svc})

	raw, _ := mailmsg.Build(mailmsg.Message{From: acct.Address, To: []string{"a@example.com"}, Subject: "s", Body: "b"}, now)
	d, err := prov.CreateDraft(ctx, provider.DraftInput{Raw: raw})
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.RequestSend(ctx, sendflow.RequestIn{Account: acct, FromAddress: acct.Address, DraftIDs: []string{d.ID}})
	if err != nil || len(out.Items) != 1 {
		t.Fatalf("RequestSend = %+v, %v", out, err)
	}
	id := out.Items[0].RequestID

	// Before the owner approves, the tick finds it and waits.
	if rep, err := sweeper.Sweep(ctx); err != nil || rep.Executed != 1 || rep.Waiting != 1 || len(prov.SentMessages()) != 0 {
		t.Fatalf("before approval: %+v, %v, sent %d", rep, err, len(prov.SentMessages()))
	}
	ap.Approve(id) // the approver's invoke is lost: nothing calls Execute
	rep, err := sweeper.Sweep(ctx)
	if err != nil || rep.Executed != 1 || rep.Settled != 1 || rep.Errors != 0 {
		t.Fatalf("the backstop tick: %+v, %v", rep, err)
	}
	if n := len(prov.SentMessages()); n != 1 {
		t.Fatalf("%d messages sent after the sweep, want 1", n)
	}
	// A late duplicate event, and more ticks: nothing goes out again.
	if _, err := svc.Execute(ctx, id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if rep, err := sweeper.Sweep(ctx); err != nil || rep.Examined != 0 {
			t.Fatalf("a settled send left a marker: %+v, %v", rep, err)
		}
	}
	if n := len(prov.SentMessages()); n != 1 {
		t.Fatalf("%d messages sent in the end, want exactly 1", n)
	}
}

// A send whose receipt can never verify is closed by the sweeper, not retried
// every minute until it ages out.
func TestSweeperClosesASendWhoseReceiptCannotVerify(t *testing.T) {
	r := newRig(t)
	sw := approvalsweep.New(r.st, r.invite, r.send, slog.New(slog.NewTextHandler(io.Discard, nil))).
		WithExecutor(failing{approvalevent.ErrReceiptInvalid})
	if _, _, err := r.st.CreateApproval(ctx, store.Approval{ID: "req_bad", Owner: "pat", Kind: store.KindEmailSend, AccountID: r.acct.ID,
		IdempotencyKey: "k_bad", Created: r.now}, r.now); err != nil {
		t.Fatal(err)
	}
	rep, err := sw.Sweep(ctx)
	if err != nil || rep.Failed != 1 || rep.Settled != 1 {
		t.Fatalf("sweep = %+v, %v, want the request closed", rep, err)
	}
	if ap, _ := r.st.GetApproval(ctx, "req_bad"); ap.Status != store.ApprovalExpired {
		t.Fatalf("status = %s, want expired", ap.Status)
	}
}

type failing struct{ err error }

func (f failing) Run(context.Context, string) error { return f.err }

type counting struct{ n int }

func (c *counting) Run(context.Context, string) error { c.n++; return nil }

// A send whose approval was consumed but whose ledger row never left claimed
// (a crash, or the kill switch flipping after consume) keeps its marker and is
// run again by the sweeper until the ledger settles.
func TestSweeperKeepsAConsumedSendUntilTheLedgerSettles(t *testing.T) {
	r := newRig(t)
	ex := &counting{}
	sw := approvalsweep.New(r.st, r.invite, r.send, slog.New(slog.NewTextHandler(io.Discard, nil))).WithExecutor(ex)
	if _, _, err := r.st.CreateApproval(ctx, store.Approval{ID: "req_c", Owner: "pat", Kind: store.KindEmailSend, AccountID: r.acct.ID,
		IdempotencyKey: "k_c", Created: r.now}, r.now); err != nil {
		t.Fatal(err)
	}
	if err := r.st.ClaimSend(ctx, store.SendRow{RequestID: "req_c", Owner: "pat", AccountID: r.acct.ID, Created: r.now}, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.TransitionApproval(ctx, "req_c", []string{store.ApprovalPending}, store.ApprovalConsumed, false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if rep, err := sw.Sweep(ctx); err != nil || rep.Executed != 1 || rep.Waiting != 1 || rep.Settled != 0 {
			t.Fatalf("sweep = %+v, %v, want the claimed send re-run and kept", rep, err)
		}
	}
	if ex.n != 2 {
		t.Fatalf("executor ran %d times, want 2", ex.n)
	}
	if _, err := r.st.AdvanceSend(ctx, "req_c", store.SendClaimed, store.SendWouldSend, "", r.now); err != nil {
		t.Fatal(err)
	}
	if rep, err := sw.Sweep(ctx); err != nil || rep.Executed != 0 || rep.Settled != 1 {
		t.Fatalf("sweep = %+v, %v, want the settled send dropped", rep, err)
	}
}
