package approver_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
)

func TestTrustResultsReachHistoryWithTheirAddresses(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	s := h.apiLogin()
	c := h.create(sendBody(work, sendOpts{To: []string{"Carol@Elsewhere.example"}}))
	h.approveSend(c.RequestID)
	id := c.RequestID

	if _, err := h.client.PushOutcome(ctx, id, api.OutcomeBody{State: "sent", Seq: 2}); err != nil {
		t.Fatal(err)
	}
	before := s.get(qapi + "history/" + id)
	if before.Code != http.StatusOK || strings.Contains(before.Body, "trust_applied") {
		t.Fatalf("before results = %d %s, want no trust_applied", before.Code, before.Body)
	}

	trust := []api.TrustResult{
		{AddressSHA256: estore.AddressSHA256("carol@elsewhere.example"), Result: estore.TrustResultKeptBlocked},
		{AddressSHA256: estore.AddressSHA256("nobody@else.example"), Result: estore.TrustResultTrusted},
	}
	got, err := h.client.PushOutcome(ctx, id, api.OutcomeBody{State: "sent", Seq: 3, Reason: "sent", Trust: trust})
	if err != nil || !got.Applied {
		t.Fatalf("results report = %+v, %v; want applied after the plain sent", got, err)
	}

	r := s.get(qapi + "history/" + id)
	if r.Code != http.StatusOK {
		t.Fatalf("history item = %d %s", r.Code, r.Body)
	}
	var item struct {
		TrustApplied []struct {
			Address string `json:"address"`
			Result  string `json:"result"`
		} `json:"trust_applied"`
	}
	if err := json.Unmarshal([]byte(r.Body), &item); err != nil {
		t.Fatal(err)
	}
	// Only the payload's own trust change is named; a hash it does not hold is left out.
	if len(item.TrustApplied) != 1 || item.TrustApplied[0].Address != "Carol@Elsewhere.example" || item.TrustApplied[0].Result != "kept_blocked" {
		t.Fatalf("trust_applied = %+v", item.TrustApplied)
	}

	// The stored metadata keeps hashes only.
	hist, _ := h.st.History(ctx, owner)
	raw, _ := json.Marshal(hist)
	if strings.Contains(strings.ToLower(string(raw)), "elsewhere.example") {
		t.Errorf("history metadata holds a recipient address: %s", raw)
	}
}

func TestOutcomeEndpointRefusesMalformedTrustResults(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.enroll()
	c := h.create(sendBody(work, sendOpts{}))
	h.approveSend(c.RequestID)
	good := estore.AddressSHA256("bob@elsewhere.example")
	var apiErr *api.Error
	for name, body := range map[string]api.OutcomeBody{
		"not sent":       {State: "failed", Seq: 3, Trust: []api.TrustResult{{AddressSHA256: good, Result: "trusted"}}},
		"plain address":  {State: "sent", Seq: 3, Trust: []api.TrustResult{{AddressSHA256: "bob@elsewhere.example", Result: "trusted"}}},
		"unknown result": {State: "sent", Seq: 3, Trust: []api.TrustResult{{AddressSHA256: good, Result: "maybe"}}},
		"too many":       {State: "sent", Seq: 3, Trust: make([]api.TrustResult, 101)},
	} {
		_, err := h.client.PushOutcome(ctx, c.RequestID, body)
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v, want 422", name, err)
		}
	}
}
