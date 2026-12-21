package sendflow_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/mailmsg"
)

// TestDraftlessSendCarriesTheAccountSignature proves a draft-less (Proton)
// send appends the account signature when the bytes are built, so the sealed
// snapshot, the approved payload hash and the delivered bytes all hold it.
func TestDraftlessSendCarriesTheAccountSignature(t *testing.T) {
	r, b := protonRig(t)
	const sig = "Pat Doe\nACME <ops>"
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{Signature: store.Ptr(sig)}); err != nil {
		t.Fatal(err)
	}
	a, err := r.st.GetAccount(ctx, r.acct.Owner, r.acct.ID)
	if err != nil || a.Signature != sig {
		t.Fatalf("stored signature = %q, %v", a.Signature, err)
	}
	r.acct = a

	it := r.requestMessage(hello)
	raw := r.snapshot(it.RequestID)
	parsed, err := mailmsg.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if want := hello.Body + "\n\n-- \n" + sig; strings.TrimRight(parsed.Body, "\n") != want {
		t.Fatalf("approved body = %q, want %q", parsed.Body, want)
	}
	ap := r.approval(it.RequestID)
	p, err := api.ParsePayload(api.KindEmailSend, ap.Payload)
	if err != nil || p.Email.RFC822SHA256 != sha(raw) || ap.RFC822SHA256 != sha(raw) {
		t.Fatalf("payload hash %q / approval hash %q do not cover the signed bytes (%s): %v", p.Email.RFC822SHA256, ap.RFC822SHA256, sha(raw), err)
	}

	r.ap.Approve(it.RequestID)
	if out, err := r.svc.Execute(ctx, it.RequestID); err != nil || out.Status != store.SendSent {
		t.Fatalf("Execute = %+v, %v", out, err)
	}
	got := b.deliveries()
	if len(got) != 1 || !bytes.Equal(bytes.TrimSuffix(got[0].data, crlf), bytes.TrimSuffix(raw, crlf)) {
		t.Fatalf("delivered bytes differ from the approved, signed bytes")
	}
}

// TestDraftlessSendWithoutSignatureIsUnchanged pins that an account with no
// signature builds exactly what mailmsg.Build makes of the compose.
func TestDraftlessSendWithoutSignatureIsUnchanged(t *testing.T) {
	r, _ := protonRig(t)
	raw := r.snapshot(r.requestMessage(hello).RequestID)
	want, err := mailmsg.Build(mailmsg.Message{From: r.acct.Address, To: hello.To, Cc: hello.Cc, Subject: hello.Subject, Body: hello.Body}, r.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, rest, _ := bytes.Cut(raw, crlf); !bytes.Equal(rest, want) {
		t.Fatalf("unsigned snapshot changed:\n%s", raw)
	}
}
