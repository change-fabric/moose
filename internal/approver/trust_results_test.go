package approver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		"too many":       {State: "sent", Seq: 3, Trust: wellFormed(101)},
	} {
		_, err := h.client.PushOutcome(ctx, c.RequestID, body)
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v, want 422", name, err)
		}
	}
}

type historyTrustItem struct {
	TrustApplied []struct {
		Address string `json:"address"`
		Result  string `json:"result"`
	} `json:"trust_applied"`
}

func TestHistoryListsEveryTrustChangeWhenResultsArePartial(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	s := h.apiLogin()
	body := sendBody(work, sendOpts{To: []string{"carol@elsewhere.example", "dave@elsewhere.example"}})
	var pl api.EmailSendPayload
	if err := json.Unmarshal(body.Payload, &pl); err != nil {
		t.Fatal(err)
	}
	pl.TrustChanges = append(pl.TrustChanges, api.TrustChange{Address: "dave@elsewhere.example", To: "trusted"})
	body.Payload, _ = json.Marshal(pl)
	c := h.create(body)
	h.approveSend(c.RequestID)
	trust := []api.TrustResult{{AddressSHA256: estore.AddressSHA256("dave@elsewhere.example"), Result: estore.TrustResultFailed}}
	if got, err := h.client.PushOutcome(ctx, c.RequestID, api.OutcomeBody{State: "sent", Seq: 3, Trust: trust}); err != nil || !got.Applied {
		t.Fatalf("results report = %+v, %v", got, err)
	}
	r := s.get(qapi + "history/" + c.RequestID)
	var item historyTrustItem
	if err := json.Unmarshal([]byte(r.Body), &item); err != nil {
		t.Fatal(err)
	}
	if len(item.TrustApplied) != 2 ||
		item.TrustApplied[0].Address != "carol@elsewhere.example" || item.TrustApplied[0].Result != "" ||
		item.TrustApplied[1].Address != "dave@elsewhere.example" || item.TrustApplied[1].Result != "failed" {
		t.Fatalf("trust_applied = %+v, want carol with no result then dave failed", item.TrustApplied)
	}
}

func TestHistoryAPINeverSendsTheRawTrustHashes(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	s := h.apiLogin()
	c := h.create(sendBody(work, sendOpts{}))
	h.approveSend(c.RequestID)
	hash := estore.AddressSHA256("bob@elsewhere.example")
	if _, err := h.client.PushOutcome(ctx, c.RequestID, api.OutcomeBody{State: "sent", Seq: 3, Trust: []api.TrustResult{{AddressSHA256: hash, Result: "trusted"}}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"history/" + c.RequestID, "history"} {
		r := s.get(qapi + path)
		if r.Code != http.StatusOK || strings.Contains(r.Body, hash) || strings.Contains(r.Body, "trust_results") {
			t.Errorf("%s = %d, holds the raw hashes: %s", path, r.Code, r.Body)
		}
	}
	if r := s.get(qapi + "history/" + c.RequestID); !strings.Contains(r.Body, `"trust_applied"`) {
		t.Errorf("history item lost trust_applied: %s", r.Body)
	}
}

func TestOutcomeEndpointAcceptsExactlyOneHundredTrustResults(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.enroll()
	c := h.create(sendBody(work, sendOpts{}))
	h.approveSend(c.RequestID)
	trust := make([]api.TrustResult, 100)
	for i := range trust {
		trust[i] = api.TrustResult{AddressSHA256: estore.AddressSHA256(fmt.Sprintf("p%d@x.org", i)), Result: estore.TrustResultTrusted}
	}
	got, err := h.client.PushOutcome(ctx, c.RequestID, api.OutcomeBody{State: "sent", Seq: 3, Trust: trust})
	if err != nil || !got.Applied {
		t.Fatalf("100 results = %+v, %v; want applied", got, err)
	}
	if req, _ := h.st.GetRequest(ctx, c.RequestID); len(req.TrustResults) != 100 {
		t.Fatalf("stored %d results, want 100", len(req.TrustResults))
	}
}

// wellFormed returns n valid results, so only their count can be wrong.
func wellFormed(n int) []api.TrustResult {
	out := make([]api.TrustResult, n)
	for i := range out {
		out[i] = api.TrustResult{AddressSHA256: estore.AddressSHA256(fmt.Sprintf("p%d@x.org", i)), Result: estore.TrustResultTrusted}
	}
	return out
}
