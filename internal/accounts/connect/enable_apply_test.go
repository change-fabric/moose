package connect_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/sendflow/flowtest"
)

// countingApprover counts Status calls and can fail them.
type countingApprover struct {
	*flowtest.Approver
	statuses atomic.Int32
	fail     atomic.Bool
}

func (c *countingApprover) Status(ctx context.Context, id string) (api.StatusResponse, error) {
	c.statuses.Add(1)
	if c.fail.Load() {
		return api.StatusResponse{}, errors.New("approver unreachable")
	}
	return c.Approver.Status(ctx, id)
}

type enableRig struct {
	*rig
	ap   *countingApprover
	acct store.Account
}

// newEnableRig wires a real sendflow.Service, over a fake approver that signs
// real receipts, into the accounts page.
func newEnableRig(t *testing.T) *enableRig {
	t.Helper()
	ap := &countingApprover{Approver: flowtest.New()}
	svc := &sendflow.Service{ReceiptKey: ap.PublicKeyPEM(), RPID: flowtest.RPID, Approver: ap}
	r := newRigWith(t, true, func(d *connect.Deps) { d.Enables = svc })
	svc.Store = r.st
	return &enableRig{rig: r, ap: ap, acct: r.seed("Work", "w@x.example", 0, store.StatusOK)}
}

// request creates the account-send-enable approval the page's button creates.
func (e *enableRig) request() string {
	e.t.Helper()
	resp, err := connect.RequestSendEnable(context.Background(), e.st, sendflow.ConnectApprover{Approver: e.ap}, e.acct, time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return resp.RequestID
}

// sendState reads the account's send capability from the JSON API.
func (e *enableRig) sendState() string {
	e.t.Helper()
	res, body := e.get(connect.APIPrefix + "accounts")
	e.wantStatus(res, http.StatusOK)
	var out connect.AccountsResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		e.t.Fatal(err)
	}
	for _, a := range out.Accounts {
		for _, c := range a.Capabilities {
			if a.ID == e.acct.ID && c.ID == connect.CapSend {
				return c.State
			}
		}
	}
	e.t.Fatal("no send capability in the API")
	return ""
}

func TestApprovedEnableTurnsSendingOnWhenTheAPILoads(t *testing.T) {
	e := newEnableRig(t)
	e.ap.Approve(e.request())
	if got := e.sendState(); got != "on" {
		t.Fatalf("send state = %q, want on", got)
	}
	if !e.account(e.acct.ID).SendEnabled {
		t.Fatal("account is not SendEnabled in the store")
	}
}

func TestApprovedEnableTurnsSendingOnWhenThePageLoads(t *testing.T) {
	e := newEnableRig(t)
	e.ap.Approve(e.request())
	res, body := e.get(connect.PagePath)
	e.wantStatus(res, http.StatusOK)
	if !strings.Contains(body, "Turn off sending") {
		t.Fatal("page does not show sending on")
	}
	if !e.account(e.acct.ID).SendEnabled {
		t.Fatal("account is not SendEnabled in the store")
	}
}

func TestPendingEnableStaysOffWithOneStatusCall(t *testing.T) {
	e := newEnableRig(t)
	e.request()
	if got := e.sendState(); got != "off" {
		t.Fatalf("send state = %q, want off", got)
	}
	if n := e.ap.statuses.Load(); n != 1 {
		t.Fatalf("Status calls = %d, want 1", n)
	}
}

func TestNoEnableRequestMakesNoStatusCall(t *testing.T) {
	e := newEnableRig(t)
	if got := e.sendState(); got != "off" {
		t.Fatalf("send state = %q, want off", got)
	}
	res, _ := e.get(connect.PagePath)
	e.wantStatus(res, http.StatusOK)
	if n := e.ap.statuses.Load(); n != 0 {
		t.Fatalf("Status calls = %d, want 0", n)
	}
}

func TestApproverErrorStillRendersOff(t *testing.T) {
	e := newEnableRig(t)
	e.ap.Approve(e.request())
	e.ap.fail.Store(true)
	if got := e.sendState(); got != "off" {
		t.Fatalf("send state = %q, want off", got)
	}
	res, body := e.get(connect.PagePath)
	e.wantStatus(res, http.StatusOK)
	wantSendOff(t, body)
	if e.account(e.acct.ID).SendEnabled {
		t.Fatal("account turned on despite the approver error")
	}
}

func TestDisableCancelsLeftoverEnableRequests(t *testing.T) {
	e := newEnableRig(t)
	first := e.request()
	resp, err := connect.RequestSendEnable(context.Background(), e.st, sendflow.ConnectApprover{Approver: e.ap}, e.acct, time.Now().Add(-20*time.Minute))
	if err != nil || resp.RequestID == first {
		t.Fatalf("second request = %v, %v; want a new request", resp.RequestID, err)
	}
	e.ap.Approve(first)
	e.ap.Approve(resp.RequestID)
	if got := e.sendState(); got != "on" {
		t.Fatalf("send state = %q, want on", got)
	}
	res, _ := e.post("/connect/accounts/"+e.acct.ID+"/disable-send", nil)
	if res.StatusCode >= 400 {
		t.Fatalf("disable-send = %d", res.StatusCode)
	}
	e.ap.statuses.Store(0)
	res, body := e.get(connect.PagePath)
	e.wantStatus(res, http.StatusOK)
	wantSendOff(t, body)
	if got := e.sendState(); got != "off" {
		t.Fatalf("send state after disable = %q, want off", got)
	}
	if e.account(e.acct.ID).SendEnabled {
		t.Fatal("a leftover approval turned sending back on")
	}
	if n := e.ap.statuses.Load(); n != 0 {
		t.Fatalf("Status calls after disable = %d, want 0", n)
	}
}

// A pending request is still open after the page loads (sending stays off);
// disabling an account that is already off cancels it, so a later approval
// cannot turn sending on.
func TestDisableWhileOffStillCancelsOpenRequests(t *testing.T) {
	e := newEnableRig(t)
	id := e.request()
	res, _ := e.post("/connect/accounts/"+e.acct.ID+"/disable-send", nil)
	if res.StatusCode >= 400 {
		t.Fatalf("disable-send = %d", res.StatusCode)
	}
	e.ap.Approve(id)
	e.ap.statuses.Store(0)
	if got := e.sendState(); got != "off" {
		t.Fatalf("send state = %q, want off", got)
	}
	if n := e.ap.statuses.Load(); n != 0 {
		t.Fatalf("Status calls = %d, want 0", n)
	}
}

// wantSendOff checks the page row reads Sending Off.
func wantSendOff(t *testing.T, body string) {
	t.Helper()
	if !strings.Contains(body, `<dt>Sending</dt><dd class="off">Off</dd>`) || strings.Contains(body, "Turn off sending") {
		t.Fatal("page does not show sending Off")
	}
}

// failingFinds is a store whose FindApprovals fails.
type failingFinds struct{ store.Store }

func (failingFinds) FindApprovals(context.Context, string, string) ([]store.Approval, error) {
	return nil, errors.New("dynamodb unreachable")
}

func TestFindApprovalsErrorIsLoggedAndThePageRenders(t *testing.T) {
	var logs bytes.Buffer
	ap := &countingApprover{Approver: flowtest.New()}
	r := newRigWith(t, true, func(d *connect.Deps) {
		d.Store = failingFinds{d.Store}
		d.Enables = &sendflow.Service{Store: d.Store, ReceiptKey: ap.PublicKeyPEM(), RPID: flowtest.RPID, Approver: ap}
		d.Log = slog.New(slog.NewTextHandler(&logs, nil))
	})
	acct := r.seed("Work", "w@x.example", 0, store.StatusOK)
	res, body := r.get(connect.PagePath)
	r.wantStatus(res, http.StatusOK)
	wantSendOff(t, body)
	if n := ap.statuses.Load(); n != 0 {
		t.Fatalf("Status calls = %d, want 0", n)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "account="+acct.ID) {
		t.Fatalf("no warning naming the account in the log:\n%s", logs.String())
	}
}

func TestNewRefusesAnApproverWithoutEnables(t *testing.T) {
	newRigWith(t, true, nil) // the default rig carries an applier
	var err error
	newRigWith(t, true, func(d *connect.Deps) {
		bad := *d
		bad.Enables = nil
		_, err = connect.New(bad)
	})
	if err == nil || !strings.Contains(err.Error(), "Enables") {
		t.Fatalf("New without Enables = %v, want an error naming Enables", err)
	}
}
