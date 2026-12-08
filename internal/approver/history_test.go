package approver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
)

// TestWritersEmitSealedShapeOnly creates a request of every kind through the
// service API, with a known marker in every field that holds message or event
// content, and asserts that no raw row of the table holds a marker or a payload
// field. From Deploy 1 on no writer leaves content in the request row (A13); it
// is sealed into the history content row and the preview.
func TestWritersEmitSealedShapeOnly(t *testing.T) {
	h := newHarness(t)
	const m = "SEALED-MARKER"
	mail := sendBody(work, sendOpts{
		Draft: "d-mail", To: []string{m + "-rcpt@elsewhere.example"}, Body: m + " body text\n",
	})
	_ = h.create(mail)
	c1 := h.create(sendBody(work, sendOpts{Draft: "d-b1", To: []string{m + "-b1@elsewhere.example"}, Body: m + " b1\n"}))
	c2 := h.create(sendBody(work, sendOpts{Draft: "d-b2", To: []string{m + "-b2@elsewhere.example"}, Body: m + " b2\n"}))
	batch, err := json.Marshal(api.BatchPayload{Owner: owner, AccountID: work.ID, FromAddress: work.Addr, Items: []api.BatchItem{
		{RequestID: c1.RequestID, PayloadSHA256: c1.PayloadSHA256}, {RequestID: c2.RequestID, PayloadSHA256: c2.PayloadSHA256},
	}})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	bpv, _ := json.Marshal(api.Preview{AccountID: work.ID, Nickname: work.Nick, FromAddress: work.Addr, AccountStatus: "ok", SendEnabled: &on})
	_ = h.create(api.CreateBody{IdempotencyKey: "batch-sealed", Kind: api.KindEmailSendBatch, Payload: batch, Preview: bpv})
	_ = h.create(inviteBody(work, inviteOpts{
		Key: "inv-sealed", Proposed: calEvent(m+" title", m+" description", m+"-att@elsewhere.example"),
	}))
	_ = h.create(enableBody(work, "enable-sealed"))
	trust, _ := json.Marshal(api.ContactTrustPayload{Owner: owner, AccountID: work.ID, Changes: []api.TrustChange{{Address: m + "-trust@x.example", To: "trusted"}}})
	tpv, _ := json.Marshal(api.Preview{AccountID: work.ID, Nickname: work.Nick, FromAddress: work.Addr, AccountStatus: "ok"})
	_ = h.create(api.CreateBody{IdempotencyKey: "trust-sealed", Kind: api.KindContactTrustBatch, Payload: trust, Preview: tpv})

	kinds := map[string]bool{}
	rows := 0
	if err := h.b.Scan(context.Background(), "", func(it estore.Item) error {
		rows++
		if bytes.Contains(it.Data, []byte(m)) {
			t.Errorf("row %s/%s holds content in the clear", it.PK, it.SK)
		}
		if strings.HasPrefix(it.PK, "REQ#") && it.SK == "META" {
			var row map[string]any
			if err := json.Unmarshal(it.Data, &row); err != nil {
				t.Fatal(err)
			}
			if _, has := row["payload"]; has {
				t.Errorf("request row %s still has a payload field", it.PK)
			}
			kinds[row["kind"].(string)] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{api.KindEmailSend, api.KindEmailSendBatch, api.KindCalendarInvite, api.KindAccountSendEnable, api.KindContactTrustBatch} {
		if !kinds[k] {
			t.Errorf("the test never wrote a %s request", k)
		}
	}
	// The content is all still there, sealed: the page renders it.
	page := h.get("/approve/r/" + c1.RequestID)
	if !strings.Contains(page.Body, m+"-b1@elsewhere.example") {
		t.Error("a sealed request no longer renders its recipient")
	}
}

// TestOutcomeEndpoint drives POST /approve/api/requests/{id}/outcome over the
// HMAC client: it needs the signature, applies and repeats idempotently, ignores
// a lower terminal report, and refuses what the graph does not allow.
func TestOutcomeEndpoint(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.enroll()
	created := h.create(sendBody(work, sendOpts{}))
	h.approveSend(created.RequestID)
	id := created.RequestID

	// Unsigned and badly signed calls are refused.
	for name, hdr := range map[string]map[string]string{"no signature": nil, "bad signature": {api.HeaderTimestamp: "1", api.HeaderSignature: "00"}} {
		r := h.do(http.MethodPost, "/approve/api/requests/"+id+"/outcome", []byte(`{"state":"sent","seq":1}`), hdr)
		if r.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, r.Code)
		}
	}

	v0, _ := h.st.Version(ctx, owner)
	got, err := h.client.PushOutcome(ctx, id, api.OutcomeBody{State: "executing", Seq: 1})
	if err != nil || !got.Applied || got.Outcome != "executing" {
		t.Fatalf("executing = %+v, %v", got, err)
	}
	if again, err := h.client.PushOutcome(ctx, id, api.OutcomeBody{State: "executing", Seq: 1}); err != nil || again.Applied || again.Ignored {
		t.Fatalf("repeat = %+v, %v; want a quiet 200", again, err)
	}
	if got, err = h.client.PushOutcome(ctx, id, api.OutcomeBody{State: "sent", Seq: 2}); err != nil || !got.Applied || got.Outcome != "sent" {
		t.Fatalf("sent = %+v, %v", got, err)
	}
	if low, err := h.client.PushOutcome(ctx, id, api.OutcomeBody{State: "failed", Seq: 3, Reason: "late"}); err != nil || low.Applied || !low.Ignored || low.Outcome != "sent" {
		t.Fatalf("a lower late report = %+v, %v; want 200 ignored", low, err)
	}
	if v1, _ := h.st.Version(ctx, owner); v1 != v0+2 {
		t.Errorf("version moved %d -> %d, want +2 (two applied reports)", v0, v1)
	}
	req, _ := h.st.GetRequest(ctx, id)
	if req.Outcome != "sent" {
		t.Errorf("stored outcome = %q", req.Outcome)
	}
	hist, _ := h.st.History(ctx, owner)
	if len(hist) == 0 || hist[0].Outcome != "sent" {
		t.Errorf("the history row did not follow the outcome: %+v", hist)
	}

	var apiErr *api.Error
	for name, tc := range map[string]struct {
		id   string
		body api.OutcomeBody
		code int
	}{
		"unknown state": {id, api.OutcomeBody{State: "authorized", Seq: 9}, http.StatusUnprocessableEntity},
		"negative seq":  {id, api.OutcomeBody{State: "sent", Seq: -1}, http.StatusUnprocessableEntity},
		"long reason":   {id, api.OutcomeBody{State: "sent", Seq: 9, Reason: strings.Repeat("x", 65)}, http.StatusUnprocessableEntity},
		"unknown id":    {"apr_nope", api.OutcomeBody{State: "sent", Seq: 1}, http.StatusNotFound},
	} {
		_, err := h.client.PushOutcome(ctx, tc.id, tc.body)
		if !errors.As(err, &apiErr) || apiErr.Status != tc.code {
			t.Errorf("%s: %v, want status %d", name, err, tc.code)
		}
	}
	// A request that was never approved takes no outcome.
	pending := h.create(sendBody(work, sendOpts{Draft: "other"}))
	if _, err := h.client.PushOutcome(ctx, pending.RequestID, api.OutcomeBody{State: "sent", Seq: 1}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Errorf("outcome for a pending request: %v, want 409", err)
	}
}
