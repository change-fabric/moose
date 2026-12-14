package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/change-fabric/moose/internal/approvalevent"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

type fakeExec struct {
	ids []string
	out sendflow.StatusOut
	err error
}

func (f *fakeExec) Execute(_ context.Context, id string) (sendflow.StatusOut, error) {
	f.ids = append(f.ids, id)
	return f.out, f.err
}

func approvalEvent(id string) json.RawMessage {
	b, _ := json.Marshal(approvalevent.Event{Source: approvalevent.Source, RequestID: id})
	return b
}

// An approval event runs the executor for the request id it names, and an API
// Gateway event or a schedule never does.
func TestApprovalEventRunsTheExecutorByRequestID(t *testing.T) {
	ex := &fakeExec{out: sendflow.StatusOut{ItemStatus: sendflow.ItemStatus{Status: "sent"}}}
	h := lambdaHandler(http.NotFoundHandler(), nil, ex, quietLog(), io.Discard)
	got, err := h(context.Background(), approvalEvent("req_1"))
	if err != nil {
		t.Fatal(err)
	}
	if res, ok := got.(approvalevent.Result); !ok || res.Status != "sent" || res.ReceiptInvalid {
		t.Fatalf("result = %#v", got)
	}
	if len(ex.ids) != 1 || ex.ids[0] != "req_1" {
		t.Fatalf("executed %v, want req_1", ex.ids)
	}
	if _, err := h(context.Background(), gwEvent("GET", "/healthz", "", "")); err != nil || len(ex.ids) != 1 {
		t.Fatalf("a REST event ran the executor: %v %v", err, ex.ids)
	}
}

// A transient failure is returned so Lambda retries the event and then
// dead-letters it; a receipt that can never verify is an answer, not a failure.
func TestApprovalEventFailureRetriesButABadReceiptDoesNot(t *testing.T) {
	ex := &fakeExec{err: errors.New("provider down")}
	h := lambdaHandler(http.NotFoundHandler(), nil, ex, quietLog(), io.Discard)
	if _, err := h(context.Background(), approvalEvent("req_1")); err == nil {
		t.Fatal("a transient failure must fail the invocation so it is retried")
	}
	ex.err = &sendflow.Error{Code: sendflow.CodeReceipt, Msg: "bad"}
	got, err := h(context.Background(), approvalEvent("req_1"))
	if res, ok := got.(approvalevent.Result); err != nil || !ok || !res.ReceiptInvalid {
		t.Fatalf("a bad receipt: %#v, %v", got, err)
	}
}

func TestApprovalEventWithoutASendEngineFailsLoudly(t *testing.T) {
	h := lambdaHandler(http.NotFoundHandler(), nil, nil, quietLog(), io.Discard)
	if _, err := h(context.Background(), approvalEvent("req_1")); err == nil {
		t.Fatal("an approval event with no send engine must fail so it dead-letters")
	}
}
