package sendflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

func (r *rig) draftTo(to ...string) string {
	r.t.Helper()
	raw, err := mailmsg.Build(mailmsg.Message{From: r.acct.Address, To: to, Subject: "s", Body: "b"}, r.clk.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	d, err := r.prov.CreateDraft(ctx, provider.DraftInput{Raw: raw})
	if err != nil {
		r.t.Fatal(err)
	}
	return d.ID
}

// writtenBefore puts a message to addr in Sent, so the request treats addr as
// known (no trust change) while it still has no contact row.
func (r *rig) writtenBefore(addr string) {
	r.prov.AddMessage(provider.Message{ID: "sent-" + addr, Mailboxes: []string{provider.MailboxSent}, To: []provider.Address{{Email: addr}}})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func resultsByAddress(rs []store.TrustResult) map[string]string {
	out := map[string]string{}
	for _, r := range rs {
		out[r.AddressSHA256] = r.Result
	}
	return out
}

func (r *rig) sentAudits(id string) int {
	r.t.Helper()
	events, err := r.st.ListAudit(ctx, r.acct.Owner, time.Time{}, 1000)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.RequestID == id && e.Tool == "email_send_status" && e.Detail == store.SendSent {
			n++
		}
	}
	return n
}

func TestEnrollRecordsTrustedAndKeptBlockedAndKeepsTags(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draftTo("ok@x.org", "Blocked@x.org", "tagged@x.org"))
	// A block set after the request still wins over the approved change.
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "blocked@x.org", Trust: store.TrustBlocked}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "tagged@x.org", Trust: store.TrustNew, Tags: []string{"vendor"}}); err != nil {
		t.Fatal(err)
	}
	if out := r.status(id); out.Status != store.SendSent {
		t.Fatalf("status = %+v", out)
	}

	row, err := r.st.GetSend(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		store.AddressSHA256("ok@x.org"):      store.TrustResultTrusted,
		store.AddressSHA256("blocked@x.org"): store.TrustResultKeptBlocked,
		store.AddressSHA256("tagged@x.org"):  store.TrustResultTrusted,
	}
	got := resultsByAddress(row.TrustResults)
	if len(got) != len(want) {
		t.Fatalf("ledger results = %+v, want %v", row.TrustResults, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("ledger result for %s = %q, want %q", k, got[k], v)
		}
	}
	if c, _ := r.st.GetContact(ctx, r.acct.ID, "tagged@x.org"); c.Trust != store.TrustTrusted || len(c.Tags) != 1 || c.Tags[0] != "vendor" {
		t.Errorf("tagged = %+v, want trusted with its tag", c)
	}
	if strings.Contains(strings.ToLower(string(mustJSON(t, row))), "x.org") {
		t.Errorf("the ledger row holds a plain address: %+v", row)
	}
	if len(r.approval(id).Snapshot) != 0 {
		t.Error("the snapshot outlived a finished send")
	}
	if n := r.sentAudits(id); n != 1 {
		t.Errorf("sent audit entries = %d, want 1", n)
	}

	// The results reach the approver after the sent report, under a later
	// sequence, so the approver does not drop them as a repeat.
	if s := p.summary(); s != "executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q", s)
	}
	if len(p.got[1].Trust) != 0 {
		t.Errorf("the sent report carried results before enrollment ran: %+v", p.got[1])
	}
	pushed := resultsByAddress(p.got[2].Trust)
	for k, v := range want {
		if pushed[k] != v {
			t.Errorf("pushed result for %s = %q, want %q", k, pushed[k], v)
		}
	}
}

func TestEnrollMarksOtherRecipientsKnown(t *testing.T) {
	r := newRig(t, true)
	r.writtenBefore("old@x.org")
	id := r.approved(r.draftTo("old@x.org"))
	if a := r.approval(id); strings.Contains(string(a.Payload), `"to":"trusted"`) {
		t.Fatalf("a recipient written to before became a trust change: %s", a.Payload)
	}
	r.status(id)
	if got := r.trustOf(r.acct.ID, "old@x.org"); got != store.TrustKnown {
		t.Fatalf("recipient is %q, want known", got)
	}
}

func TestASendWithoutTrustChangesPushesNoTrustReport(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "friend@x.org", Trust: store.TrustTrusted}); err != nil {
		t.Fatal(err)
	}
	id := r.approved(r.draftTo("friend@x.org"))
	r.status(id)
	if s := p.summary(); s != "executing/1 sent/2" {
		t.Fatalf("pushed %q, want no trust report", s)
	}
	if row, _ := r.st.GetSend(ctx, id); len(row.TrustResults) != 0 {
		t.Errorf("results = %+v", row.TrustResults)
	}
}

func TestADryRunRecordsNoTrustResults(t *testing.T) {
	r := newRig(t, false)
	id := r.approved(r.draftTo("new@x.org"))
	if out := r.status(id); out.Status != store.SendWouldSend {
		t.Fatalf("status = %+v", out)
	}
	if row, _ := r.st.GetSend(ctx, id); len(row.TrustResults) != 0 {
		t.Errorf("a dry run recorded results: %+v", row.TrustResults)
	}
}

func TestAReplayedStatusRecordsTrustResultsOnce(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draftTo("new@x.org"))
	r.status(id)
	r.status(id)
	row, _ := r.st.GetSend(ctx, id)
	if row.Seq != 3 || len(row.TrustResults) != 1 {
		t.Fatalf("row = %+v", row)
	}
	if s := p.summary(); s != "executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q", s)
	}
}

func newAddrs(n int) []string {
	var to []string
	for i := range n {
		to = append(to, fmt.Sprintf("u%03d@x.org", i))
	}
	return to
}

// A send whose trust changes would not fit one contact batch is refused at
// request time, so enrollment never meets a batch it cannot apply.
func TestARequestOverTheTrustBatchCapIsRefused(t *testing.T) {
	r := newRig(t, true)
	_, err := r.svc.RequestSend(ctx, sendflow.RequestIn{Account: r.acct, FromAddress: r.acct.Address, DraftIDs: []string{r.draftTo(newAddrs(store.MaxContactBatch + 1)...)}})
	e := r.refusal(err)
	if e.Code != sendflow.CodeTooManyNew || !strings.Contains(e.Msg, fmt.Sprintf("add %d new trusted contacts; the limit is %d", store.MaxContactBatch+1, store.MaxContactBatch)) {
		t.Fatalf("refusal = %+v", e)
	}
}

func TestARequestAtTheTrustBatchCapEnrollsEveryone(t *testing.T) {
	r := newRig(t, true)
	to := newAddrs(store.MaxContactBatch)
	id := r.approved(r.draftTo(to...))
	r.status(id)
	row, _ := r.st.GetSend(ctx, id)
	if len(row.TrustResults) != len(to) {
		t.Fatalf("results = %d, want %d", len(row.TrustResults), len(to))
	}
	for _, res := range row.TrustResults {
		if res.Result != store.TrustResultTrusted {
			t.Fatalf("result = %+v, want trusted", res)
		}
	}
}

// The send that costs enrollment the most writes policy allows has
// mailmsg.MaxRecipients recipients: the Sent lookups find the first ones
// known (each a known mark, no contact yet), the cap of new recipients follow
// (each a trust change), and the rest already have contacts (no write). It
// enrolls in one transaction, which a send of 100 writes plus the claim
// would not.
func TestTheLargestAllowedEnrollFitsOneTransaction(t *testing.T) {
	r := newRig(t, true)
	to := newAddrs(mailmsg.MaxRecipients)
	const lookups = 10 // sendflow's maxSenderLookups; more would read as new
	for _, addr := range to[:lookups] {
		r.writtenBefore(addr)
	}
	for _, addr := range to[lookups+store.MaxContactBatch:] {
		if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: addr, Trust: store.TrustKnown}); err != nil {
			t.Fatal(err)
		}
	}
	id := r.approved(r.draftTo(to...))
	counter := &countBatches{Store: r.st}
	r.svc.Store = counter
	r.status(id)
	if counter.n != 1 {
		t.Fatalf("contact batches = %d, want exactly 1", counter.n)
	}
	if _, err := r.st.GetContactBatch(ctx, id+"#1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a request within the cap was split into a second batch")
	}
	row, _ := r.st.GetSend(ctx, id)
	if len(row.TrustResults) != store.MaxContactBatch {
		t.Fatalf("results = %d, want the %d trust changes applied", len(row.TrustResults), store.MaxContactBatch)
	}
	for _, res := range row.TrustResults {
		if res.Result != store.TrustResultTrusted {
			t.Fatalf("result = %+v, want trusted", res)
		}
	}
	if got := r.trustOf(r.acct.ID, to[0]); got != store.TrustKnown {
		t.Fatalf("a recipient found in Sent is %q, want known", got)
	}
}

// countBatches counts contact batches; with no contention each is one
// transaction.
type countBatches struct {
	store.Store
	n int
}

func (c *countBatches) ApplyContactBatch(ctx context.Context, row store.ContactBatchRow, addrs []string) (store.ContactBatchRow, error) {
	c.n++
	return c.Store.ApplyContactBatch(ctx, row, addrs)
}

// deleteFails cannot drop the snapshot.
type deleteFails struct{ store.Store }

func (d deleteFails) TransitionApproval(ctx context.Context, id string, from []string, to string, clear bool) (store.Approval, error) {
	if clear {
		return store.Approval{}, errors.New("store down")
	}
	return d.Store.TransitionApproval(ctx, id, from, to, clear)
}

// A failed snapshot delete keeps the post-send work pending, though the rest
// of it lands, and recovery retries the delete until the snapshot is gone.
func TestAFailedSnapshotDeleteIsRetried(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draftTo("a@x.org"))
	r.svc.Store = deleteFails{r.st}
	r.status(id)
	if row := r.row(id); !row.PostSendPending || len(row.TrustResults) != 1 {
		t.Fatalf("row = %+v, want results recorded and work pending", row)
	}
	if len(r.approval(id).Snapshot) == 0 {
		t.Fatal("test setup: the snapshot is already gone")
	}
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.status(id) // still failing: stays pending
	if !r.row(id).PostSendPending {
		t.Fatal("the row was marked done while the snapshot was held")
	}
	r.svc.Store = r.st
	r.status(id)
	if len(r.approval(id).Snapshot) != 0 || r.row(id).PostSendPending {
		t.Fatalf("row = %+v, want the snapshot gone and the work done", r.row(id))
	}
	if r.sentAudits(id) != 1 {
		t.Fatalf("sent audit entries = %d, want 1", r.sentAudits(id))
	}
}

func TestASecondFinishWritesNoDuplicateAudit(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	// Recovery, then a replay of the whole post-send work by a second read.
	r.status(id)
	r.status(id)
	if n := r.sentAudits(id); n != 1 {
		t.Fatalf("sent audit entries = %d, want 1", n)
	}
}

// batchFails refuses every contact batch, the way a store outage would.
type batchFails struct{ store.Store }

func (batchFails) ApplyContactBatch(context.Context, store.ContactBatchRow, []string) (store.ContactBatchRow, error) {
	return store.ContactBatchRow{}, errors.New("store down")
}

// A failed batch applies nothing and records nothing, but the snapshot is
// dropped at once: retries read only the payload. Recovery past the grace
// applies the whole batch and clears the pending mark.
func TestAFailedBatchDropsTheSnapshotAndRecoversLater(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draftTo("a@x.org", "b@x.org"))
	r.svc.Store = batchFails{r.st}
	r.status(id)
	for _, addr := range []string{"a@x.org", "b@x.org"} {
		if got := r.trustOf(r.acct.ID, addr); got != store.TrustNew {
			t.Fatalf("%s is %q after a failed batch, want untouched", addr, got)
		}
	}
	if row := r.row(id); len(row.TrustResults) != 0 || !row.PostSendPending {
		t.Fatalf("row = %+v, want no results and work pending", row)
	}
	if len(r.approval(id).Snapshot) != 0 {
		t.Fatal("the snapshot was kept to drive a retry")
	}
	r.svc.Store = r.st
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.status(id)
	row := r.row(id)
	got := resultsByAddress(row.TrustResults)
	if len(got) != 2 || got[store.AddressSHA256("a@x.org")] != store.TrustResultTrusted || got[store.AddressSHA256("b@x.org")] != store.TrustResultTrusted {
		t.Fatalf("recovered results = %+v", row.TrustResults)
	}
	if row.PostSendPending {
		t.Fatal("the pending mark outlived the work")
	}
}

// A send with no trust changes still owes its known marks; a failed batch for
// them is retried too.
func TestAFailedKnownOnlyBatchIsRetried(t *testing.T) {
	r := newRig(t, true)
	r.writtenBefore("old@x.org")
	id := r.approved(r.draftTo("old@x.org"))
	r.svc.Store = batchFails{r.st}
	r.status(id)
	if !r.row(id).PostSendPending || r.trustOf(r.acct.ID, "old@x.org") != store.TrustNew {
		t.Fatalf("row = %+v, want work pending and no contact", r.row(id))
	}
	r.svc.Store = r.st
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.status(id)
	if got := r.trustOf(r.acct.ID, "old@x.org"); got != store.TrustKnown || r.row(id).PostSendPending {
		t.Fatalf("recipient %q, row %+v, want known and done", got, r.row(id))
	}
}

// auditFails loses the sent audit entry.
type auditFails struct{ store.Store }

func (auditFails) AppendAuditOnce(context.Context, store.AuditEvent, string) error {
	return errors.New("store down")
}

func TestAFailedAuditIsRetried(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draftTo("a@x.org"))
	r.svc.Store = auditFails{r.st}
	r.status(id)
	if !r.row(id).PostSendPending || r.sentAudits(id) != 0 {
		t.Fatalf("row = %+v, want work pending and no audit", r.row(id))
	}
	r.svc.Store = r.st
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.status(id)
	if r.sentAudits(id) != 1 || r.row(id).PostSendPending {
		t.Fatalf("row = %+v, audits %d, want one audit and done", r.row(id), r.sentAudits(id))
	}
}

// trustWriteFails loses the results write.
type trustWriteFails struct{ store.Store }

func (trustWriteFails) RecordSendTrust(context.Context, string, []store.TrustResult, time.Time) (store.SendRow, error) {
	return store.SendRow{}, errors.New("store down")
}

// After a lost results write, recovery reports the batch that was applied: a
// block the owner sets afterwards does not change the recorded outcome, and
// recovery writes no contact over it.
func TestALaterStatusReadRecordsLostTrustResultsAndKeepsALaterBlock(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draftTo("ok@x.org", "later@x.org"))
	r.svc.Store = trustWriteFails{r.st}
	r.status(id)
	if row, _ := r.st.GetSend(ctx, id); len(row.TrustResults) != 0 {
		t.Fatalf("results were written: %+v", row.TrustResults)
	}
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "later@x.org", Trust: store.TrustBlocked}); err != nil {
		t.Fatal(err)
	}
	r.svc.Store = r.st
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	if out := r.status(id); out.Status != store.SendSent {
		t.Fatalf("status = %+v", out)
	}
	row, _ := r.st.GetSend(ctx, id)
	got := resultsByAddress(row.TrustResults)
	if got[store.AddressSHA256("ok@x.org")] != store.TrustResultTrusted || got[store.AddressSHA256("later@x.org")] != store.TrustResultTrusted {
		t.Fatalf("recovered results = %+v, want what the applied batch did", row.TrustResults)
	}
	if r.trustOf(r.acct.ID, "later@x.org") != store.TrustBlocked {
		t.Fatal("recovery overwrote a block")
	}
	if s := p.summary(); s != "executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q", s)
	}
}

// A status read right after sent can overtake the call that sent and is still
// finishing. It must leave the row alone until the grace period passes.
func TestRecoveryWaitsOutTheGraceAfterSent(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("new@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace - time.Second)
	r.status(id)
	if row, _ := r.st.GetSend(ctx, id); len(row.TrustResults) != 0 {
		t.Fatalf("recovered inside the grace period: %+v", row.TrustResults)
	}
	r.clk.Advance(time.Second)
	r.status(id)
	row, _ := r.st.GetSend(ctx, id)
	if len(row.TrustResults) != 1 || row.TrustResults[0].Result != store.TrustResultTrusted {
		t.Fatalf("after the grace period results = %+v, want new@x.org trusted", row.TrustResults)
	}
}

// crashBeforeEnroll leaves the state a call that died right after the move to
// sent leaves: the snapshot still held, no contact batch, no results, no sent
// audit, and the post-send work pending.
type crashBeforeEnroll struct{ store.Store }

func (crashBeforeEnroll) ApplyContactBatch(context.Context, store.ContactBatchRow, []string) (store.ContactBatchRow, error) {
	return store.ContactBatchRow{}, errors.New("crashed")
}

func (crashBeforeEnroll) RecordSendTrust(context.Context, string, []store.TrustResult, time.Time) (store.SendRow, error) {
	return store.SendRow{}, errors.New("crashed")
}

func (crashBeforeEnroll) AppendAuditOnce(context.Context, store.AuditEvent, string) error {
	return errors.New("crashed")
}

func (crashBeforeEnroll) MarkPostSendDone(context.Context, string) error {
	return errors.New("crashed")
}

func (c crashBeforeEnroll) TransitionApproval(ctx context.Context, id string, from []string, to string, clear bool) (store.Approval, error) {
	if clear {
		return store.Approval{}, errors.New("crashed")
	}
	return c.Store.TransitionApproval(ctx, id, from, to, clear)
}

func (r *rig) crashedSend(to ...string) string {
	r.t.Helper()
	id := r.approved(r.draftTo(to...))
	r.svc.Store = crashBeforeEnroll{r.st}
	if out := r.status(id); out.Status != store.SendSent {
		r.t.Fatalf("status = %+v", out)
	}
	r.svc.Store = r.st
	if row := r.row(id); row.State != store.SendSent || len(row.TrustResults) != 0 || !row.PostSendPending {
		r.t.Fatalf("crash left row %+v, want sent, no results, work pending", row)
	}
	if len(r.approval(id).Snapshot) == 0 || r.sentAudits(id) != 0 {
		r.t.Fatal("the crash ran the cleanup it should have skipped")
	}
	for _, addr := range to {
		if got := r.trustOf(r.acct.ID, strings.ToLower(addr)); got == store.TrustTrusted {
			r.t.Fatalf("%s is trusted before recovery", addr)
		}
	}
	return id
}

func TestRecoveryFinishesASendThatCrashedBeforeEnroll(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	r.writtenBefore("old@x.org")
	id := r.crashedSend("new@x.org", "tagged@x.org", "old@x.org")
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "tagged@x.org", Trust: store.TrustNew, Tags: []string{"vendor"}}); err != nil {
		t.Fatal(err)
	}
	sent := r.row(id).SentAt
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.status(id)
	row, _ := r.st.GetSend(ctx, id)
	got := resultsByAddress(row.TrustResults)
	for _, addr := range []string{"new@x.org", "tagged@x.org"} {
		if tr := r.trustOf(r.acct.ID, addr); tr != store.TrustTrusted {
			t.Errorf("%s is %q after recovery, want trusted", addr, tr)
		}
		if got[store.AddressSHA256(addr)] != store.TrustResultTrusted {
			t.Errorf("result for %s = %q, want trusted", addr, got[store.AddressSHA256(addr)])
		}
	}
	if c, _ := r.st.GetContact(ctx, r.acct.ID, "tagged@x.org"); len(c.Tags) != 1 || c.Tags[0] != "vendor" {
		t.Errorf("recovery dropped the owner's tag: %+v", c)
	}
	if tr := r.trustOf(r.acct.ID, "old@x.org"); tr != store.TrustKnown {
		t.Errorf("the other recipient is %q after recovery, want known", tr)
	}
	if len(r.approval(id).Snapshot) != 0 {
		t.Error("recovery kept the snapshot")
	}
	if n := r.sentAudits(id); n != 1 {
		t.Errorf("sent audit entries = %d, want 1", n)
	}
	events, _ := r.st.ListAudit(ctx, r.acct.Owner, time.Time{}, 100)
	for _, e := range events {
		if e.RequestID == id && e.Detail == store.SendSent && !e.At.Equal(sent) {
			t.Errorf("recovered audit at %v, want the sent time %v", e.At, sent)
		}
	}
	if row.PostSendPending {
		t.Error("the pending mark outlived the work")
	}
	// A second read past the grace changes nothing and pushes nothing new.
	r.status(id)
	if again, _ := r.st.GetSend(ctx, id); again.Seq != row.Seq {
		t.Errorf("a repeat recovery moved the row: seq %d, want %d", again.Seq, row.Seq)
	}
	if s := p.summary(); s != "executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q", s)
	}
}

func TestRecoveryFinishesACrashedSendWithoutTrustChanges(t *testing.T) {
	r := newRig(t, true)
	r.writtenBefore("old@x.org")
	id := r.crashedSend("old@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.status(id)
	if tr := r.trustOf(r.acct.ID, "old@x.org"); tr != store.TrustKnown {
		t.Errorf("recipient is %q after recovery, want known", tr)
	}
	if len(r.approval(id).Snapshot) != 0 {
		t.Error("recovery kept the snapshot")
	}
	if n := r.sentAudits(id); n != 1 {
		t.Errorf("sent audit entries = %d, want 1", n)
	}
	if row := r.row(id); len(row.TrustResults) != 0 || row.PostSendPending {
		t.Errorf("row = %+v, want no results and done", row)
	}
}

// The sweeper finishes a crashed send nobody reads again, and the row then
// leaves the sweep index.
func TestTheSweeperFinishesACrashedSend(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace - time.Second)
	if rep, err := r.svc.SweepSends(ctx); err != nil || rep.Recovered != 0 {
		t.Fatalf("inside the grace: %+v %v, want nothing recovered", rep, err)
	}
	r.clk.Advance(time.Second)
	rep, err := r.svc.SweepSends(ctx)
	if err != nil || rep.Recovered != 1 {
		t.Fatalf("sweep = %+v %v, want one recovered", rep, err)
	}
	if row := r.row(id); len(row.TrustResults) != 1 || row.PostSendPending {
		t.Fatalf("row = %+v, want results and done", row)
	}
	if r.trustOf(r.acct.ID, "a@x.org") != store.TrustTrusted || len(r.approval(id).Snapshot) != 0 || r.sentAudits(id) != 1 {
		t.Fatal("the sweeper did not finish the post-send work")
	}
	if rows, _ := r.st.ListSendSweep(ctx); len(rows) != 0 {
		t.Fatalf("rows still indexed: %+v", rows)
	}
}

func TestRecoveryAfterACrashKeepsABlock(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("blocked@x.org", "done@x.org")
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "blocked@x.org", Trust: store.TrustBlocked}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "done@x.org", Trust: store.TrustTrusted}); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.status(id)
	if got := r.trustOf(r.acct.ID, "blocked@x.org"); got != store.TrustBlocked {
		t.Fatalf("recovery turned a block into %q", got)
	}
	row, _ := r.st.GetSend(ctx, id)
	got := resultsByAddress(row.TrustResults)
	if got[store.AddressSHA256("blocked@x.org")] != store.TrustResultKeptBlocked || got[store.AddressSHA256("done@x.org")] != store.TrustResultTrusted {
		t.Fatalf("results = %+v", row.TrustResults)
	}
}

// A failing batch during recovery applies and records nothing and leaves the
// work pending, so the next read retries.
func TestRecoveryAfterACrashRetriesAFailedBatch(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org", "b@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.Store = batchFails{r.st}
	r.status(id)
	if row := r.row(id); len(row.TrustResults) != 0 || !row.PostSendPending {
		t.Fatalf("a failed batch left row %+v", row)
	}
	if r.trustOf(r.acct.ID, "a@x.org") == store.TrustTrusted {
		t.Fatal("a failed recovery applied part of the batch")
	}
	r.svc.Store = r.st
	r.status(id)
	if row, _ := r.st.GetSend(ctx, id); len(row.TrustResults) != 2 {
		t.Fatalf("after the error cleared results = %+v", row.TrustResults)
	}
}

// stall runs hook inside the first contact batch, before it reaches the
// store, as a call that sent and then stalled past the grace would.
type stall struct {
	store.Store
	hook func()
}

func (s *stall) ApplyContactBatch(ctx context.Context, row store.ContactBatchRow, addrs []string) (store.ContactBatchRow, error) {
	if h := s.hook; h != nil {
		s.hook = nil
		h()
	}
	return s.Store.ApplyContactBatch(ctx, row, addrs)
}

// A recovery that runs while the original call is stalled in enroll, and the
// original call when it resumes, report the same results once and leave one
// sent audit entry.
func TestAStalledEnrollAndARecoveryAgree(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draftTo("a@x.org", "b@x.org"))
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "b@x.org", Trust: store.TrustBlocked}); err != nil {
		t.Fatal(err)
	}
	st := &stall{Store: r.st}
	st.hook = func() {
		r.clk.Advance(sendflow.TrustRecoveryGrace)
		r.status(id) // the recovery, through the same service
	}
	r.svc.Store = st
	r.status(id)
	row, _ := r.st.GetSend(ctx, id)
	got := resultsByAddress(row.TrustResults)
	if len(got) != 2 || got[store.AddressSHA256("a@x.org")] != store.TrustResultTrusted || got[store.AddressSHA256("b@x.org")] != store.TrustResultKeptBlocked {
		t.Fatalf("results = %+v", row.TrustResults)
	}
	if n := r.sentAudits(id); n != 1 {
		t.Errorf("sent audit entries = %d, want 1", n)
	}
	if s := p.summary(); strings.Count(s, "sent/") != 2 {
		t.Fatalf("pushed %q, want one sent report and one trust report", s)
	}
}

// approvalAs answers GetApproval for one request as the test sets it: reaped
// (ErrNotFound), unreadable (a transient error) or with a bad payload.
type approvalAs struct {
	store.Store
	id  string
	err error
	bad bool
}

func (a approvalAs) GetApproval(ctx context.Context, id string) (store.Approval, error) {
	if id != a.id {
		return a.Store.GetApproval(ctx, id)
	}
	if a.err != nil {
		return store.Approval{}, a.err
	}
	ap, err := a.Store.GetApproval(ctx, id)
	if a.bad {
		ap.Payload = []byte("{not json")
	}
	return ap, err
}

func (r *rig) abandonAudits(id, reason string) int {
	r.t.Helper()
	events, err := r.st.ListAudit(ctx, r.acct.Owner, time.Time{}, 1000)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.RequestID == id && e.Detail == "post_send_abandoned:"+reason {
			n++
			if len(e.Recipients) != 0 || e.BodySHA256 != "" {
				r.t.Errorf("the abandon entry carries content: %+v", e)
			}
		}
	}
	return n
}

func (r *rig) indexed(id string) bool {
	r.t.Helper()
	rows, err := r.st.ListSendSweep(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, row := range rows {
		if row.RequestID == id {
			return true
		}
	}
	return false
}

// A sent row whose approval was reaped before its post-send work ran is
// abandoned once, is not a sweep error, and leaves the sweep index.
func TestTheSweeperAbandonsPostSendWorkWhoseApprovalIsGone(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.Store = approvalAs{Store: r.st, id: id, err: store.ErrNotFound}
	rep, err := r.svc.SweepSends(ctx)
	if err != nil || rep.Abandoned != 1 || rep.Errors != 0 {
		t.Fatalf("sweep = %+v %v, want one abandoned and no error", rep, err)
	}
	if r.indexed(id) || r.row(id).PostSendPending {
		t.Fatalf("row = %+v, want it out of the index", r.row(id))
	}
	if rep, err := r.svc.SweepSends(ctx); err != nil || rep.Examined != 0 {
		t.Fatalf("second sweep = %+v %v, want nothing to do", rep, err)
	}
	if n := r.abandonAudits(id, "approval_gone"); n != 1 {
		t.Fatalf("abandon audit entries = %d, want 1", n)
	}
}

func TestPostSendWorkWithABadPayloadIsAbandoned(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.Store = approvalAs{Store: r.st, id: id, bad: true}
	rep, err := r.svc.SweepSends(ctx)
	if err != nil || rep.Abandoned != 1 {
		t.Fatalf("sweep = %+v %v, want one abandoned", rep, err)
	}
	if r.indexed(id) || r.abandonAudits(id, "bad_payload") != 1 {
		t.Fatal("a bad payload was not abandoned once")
	}
	if len(r.approval(id).Snapshot) != 0 {
		t.Fatal("abandoning kept the snapshot")
	}
}

// A transient failure keeps the work pending and counts as a sweep error
// until it clears; past PostSendMaxAge it is abandoned instead.
func TestATransientPostSendFailureKeepsRetryingUntilItIsTooOld(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.Store = approvalAs{Store: r.st, id: id, err: errors.New("store down")}
	for range 2 {
		rep, err := r.svc.SweepSends(ctx)
		if err == nil || rep.Errors != 1 || rep.Abandoned != 0 {
			t.Fatalf("sweep = %+v %v, want an error and a retry", rep, err)
		}
		if !r.indexed(id) || !r.row(id).PostSendPending {
			t.Fatal("a transient failure dropped the work")
		}
	}
	r.clk.Advance(sendflow.PostSendMaxAge)
	rep, err := r.svc.SweepSends(ctx)
	if err != nil || rep.Abandoned != 1 || r.indexed(id) || r.abandonAudits(id, "expired") != 1 {
		t.Fatalf("sweep = %+v %v, want the old work abandoned", rep, err)
	}
}

// countedApproval fails GetApproval for one request with err and counts the
// calls, so a test can see each retry of the post-send work.
type countedApproval struct {
	store.Store
	id    string
	err   error
	calls *int
}

func (c countedApproval) GetApproval(ctx context.Context, id string) (store.Approval, error) {
	if id != c.id {
		return c.Store.GetApproval(ctx, id)
	}
	*c.calls++
	return store.Approval{}, c.err
}

// The expiry window is exactly seven days from the send: a transient failure
// one nanosecond short of it is retried, and at it the work is abandoned. The
// literal pins the window, so changing PostSendMaxAge fails here.
func TestPostSendWorkExpiresSevenDaysAfterTheSend(t *testing.T) {
	r := newRig(t, true)
	sent := r.clk.Now().Truncate(time.Second).Add(time.Hour + 123456789*time.Nanosecond)
	r.clk.Advance(sent.Sub(r.clk.Now()))
	id := r.crashedSend("a@x.org")
	// A later write moves Updated two hours past SentAt, so a window anchored
	// on Updated would not expire at the deadline checked below.
	r.clk.Advance(2 * time.Hour)
	if _, err := r.st.PatchSend(ctx, id, store.SendSent, store.SendSent, store.SendPatch{}, r.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(id); !row.SentAt.Equal(sent) || !row.Updated.Equal(sent.Add(2*time.Hour)) {
		t.Fatalf("stored SentAt, Updated = %v, %v, want %v and two hours later", row.SentAt, row.Updated, sent)
	}
	deadline := sent.Add(7 * 24 * time.Hour)
	errDown := errors.New("store down")
	calls := 0
	r.svc.Store = countedApproval{Store: r.st, id: id, err: errDown, calls: &calls}
	for _, before := range []time.Duration{time.Second, time.Nanosecond} {
		r.clk.Advance(deadline.Add(-before).Sub(r.clk.Now()))
		was := calls
		rep, err := r.svc.SweepSends(ctx)
		if err == nil || rep.Errors != 1 || calls != was+1 || rep.Abandoned != 0 || !r.indexed(id) || !r.row(id).PostSendPending {
			t.Fatalf("sweep %v before seven days = %+v %v (%d new calls), want one retry that hit the store error", before, rep, err, calls-was)
		}
	}
	r.clk.Advance(time.Nanosecond)
	rep, err := r.svc.SweepSends(ctx)
	if err != nil || rep.Abandoned != 1 || r.indexed(id) || r.abandonAudits(id, "expired") != 1 {
		t.Fatalf("sweep at seven days = %+v %v, want the work abandoned as expired", rep, err)
	}
}

func TestATransientPostSendFailureFinishesOnceItClears(t *testing.T) {
	r := newRig(t, true)
	id := r.crashedSend("a@x.org")
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.Store = approvalAs{Store: r.st, id: id, err: errors.New("store down")}
	if _, err := r.svc.SweepSends(ctx); err == nil {
		t.Fatal("want a sweep error")
	}
	r.svc.Store = r.st
	rep, err := r.svc.SweepSends(ctx)
	if err != nil || rep.Recovered != 1 || r.indexed(id) || r.trustOf(r.acct.ID, "a@x.org") != store.TrustTrusted {
		t.Fatalf("sweep = %+v %v, want the work finished", rep, err)
	}
}
