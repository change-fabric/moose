package sendflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// putFails refuses to write one contact, the way a store outage would.
type putFails struct {
	store.Store
	addr string
}

func (p putFails) PutContact(ctx context.Context, c store.Contact) error {
	if c.Address == p.addr {
		return errors.New("store down")
	}
	return p.Store.PutContact(ctx, c)
}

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

func TestEnrollRecordsTrustedKeptBlockedAndFailed(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draftTo("ok@x.org", "Blocked@x.org", "broken@x.org"))
	// A block set after the request still wins over the approved change.
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "blocked@x.org", Trust: store.TrustBlocked}); err != nil {
		t.Fatal(err)
	}
	r.svc.Store = putFails{Store: r.st, addr: "broken@x.org"}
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
		store.AddressSHA256("broken@x.org"):  store.TrustResultFailed,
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
	if strings.Contains(strings.ToLower(string(mustJSON(t, row))), "x.org") {
		t.Errorf("the ledger row holds a plain address: %+v", row)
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

// getFails cannot read one contact, so its trust is unknown.
type getFails struct {
	store.Store
	addr string
}

func (g getFails) GetContact(ctx context.Context, accountID, addr string) (store.Contact, error) {
	if addr == g.addr {
		return store.Contact{}, errors.New("store down")
	}
	return g.Store.GetContact(ctx, accountID, addr)
}

func TestEnrollDoesNotTrustAContactItCannotRead(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draftTo("maybe@x.org"))
	if err := r.st.PutContact(ctx, store.Contact{AccountID: r.acct.ID, Address: "maybe@x.org", Trust: store.TrustBlocked}); err != nil {
		t.Fatal(err)
	}
	r.svc.Store = getFails{Store: r.st, addr: "maybe@x.org"}
	r.status(id)
	if got := r.trustOf(r.acct.ID, "maybe@x.org"); got != store.TrustBlocked {
		t.Fatalf("an unreadable contact became %q, want the block kept", got)
	}
	row, _ := r.st.GetSend(ctx, id)
	if len(row.TrustResults) != 1 || row.TrustResults[0].Result != store.TrustResultFailed {
		t.Fatalf("results = %+v, want failed", row.TrustResults)
	}
}

// trustWriteFails loses the results write, as a crash after the move to sent would.
type trustWriteFails struct{ store.Store }

func (trustWriteFails) RecordSendTrust(context.Context, string, []store.TrustResult, time.Time) (store.SendRow, error) {
	return store.SendRow{}, errors.New("store down")
}

func TestALaterStatusReadRecordsLostTrustResultsWithoutWritingContacts(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draftTo("ok@x.org", "later@x.org"))
	r.svc.Store = trustWriteFails{r.st}
	r.status(id)
	if row, _ := r.st.GetSend(ctx, id); len(row.TrustResults) != 0 {
		t.Fatalf("results were written: %+v", row.TrustResults)
	}
	// After the send, the owner blocks one; recovery must report it, not undo it.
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
	if got[store.AddressSHA256("ok@x.org")] != store.TrustResultTrusted || got[store.AddressSHA256("later@x.org")] != store.TrustResultKeptBlocked {
		t.Fatalf("recovered results = %+v", row.TrustResults)
	}
	if r.trustOf(r.acct.ID, "later@x.org") != store.TrustBlocked {
		t.Fatal("recovery overwrote a block")
	}
	if s := p.summary(); s != "executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q", s)
	}
}

func TestRecoveryRetriesAContactItCannotRead(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draftTo("ok@x.org", "gone@x.org"))
	r.svc.Store = trustWriteFails{r.st}
	r.status(id)
	r.clk.Advance(sendflow.TrustRecoveryGrace)
	r.svc.Store = getFails{Store: r.st, addr: "gone@x.org"}
	r.status(id)
	if row, _ := r.st.GetSend(ctx, id); len(row.TrustResults) != 0 {
		t.Fatalf("a read error during recovery recorded %+v, want nothing", row.TrustResults)
	}
	r.svc.Store = r.st
	r.status(id)
	row, _ := r.st.GetSend(ctx, id)
	got := resultsByAddress(row.TrustResults)
	if got[store.AddressSHA256("ok@x.org")] != store.TrustResultTrusted || got[store.AddressSHA256("gone@x.org")] != store.TrustResultTrusted {
		t.Fatalf("after the error cleared results = %+v, want both trusted", row.TrustResults)
	}
}

// A status read right after sent can overtake the call that sent and is still
// enrolling. It must leave the results alone until the grace period passes.
func TestRecoveryWaitsOutTheGraceAfterSent(t *testing.T) {
	r := newRig(t, true)
	id := r.approved(r.draftTo("new@x.org"))
	r.svc.Store = trustWriteFails{r.st}
	r.status(id)
	r.svc.Store = r.st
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
