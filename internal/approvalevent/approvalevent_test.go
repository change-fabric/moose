package approvalevent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

type fakeAPI struct {
	in  []*lambda.InvokeInput
	out *lambda.InvokeOutput
	err error
}

func (f *fakeAPI) Invoke(_ context.Context, in *lambda.InvokeInput, _ ...func(*lambda.Options)) (*lambda.InvokeOutput, error) {
	f.in = append(f.in, in)
	if f.out == nil {
		return &lambda.InvokeOutput{StatusCode: 202}, f.err
	}
	return f.out, f.err
}

func TestParseAcceptsOnlyAnApprovalEvent(t *testing.T) {
	if id, ok := Parse([]byte(`{"source":"moose.approval","request_id":"req_1"}`)); !ok || id != "req_1" {
		t.Fatalf("Parse = %q, %v", id, ok)
	}
	for _, raw := range []string{`{"source":"other","request_id":"req_1"}`, `{"source":"moose.approval"}`, `{"detail-type":"Scheduled Event"}`, `{"version":"2.0","rawPath":"/x"}`, `nope`} {
		if id, ok := Parse([]byte(raw)); ok {
			t.Errorf("Parse(%s) = %q, want not an approval event", raw, id)
		}
	}
}

func TestApprovedQueuesOneEventPerIdCarryingOnlyTheRequestId(t *testing.T) {
	f := &fakeAPI{}
	Invoker{API: f, Function: "moose-email-prod"}.Approved(context.Background(), "a", "b")
	if len(f.in) != 2 {
		t.Fatalf("%d invokes, want 2", len(f.in))
	}
	for i, in := range f.in {
		if *in.FunctionName != "moose-email-prod" || in.InvocationType != lambdatypes.InvocationTypeEvent {
			t.Errorf("invoke %d = %s %s, want an event invocation of moose-email-prod", i, *in.FunctionName, in.InvocationType)
		}
		var m map[string]string
		if err := json.Unmarshal(in.Payload, &m); err != nil || len(m) != 2 || m["source"] != Source || m["request_id"] != []string{"a", "b"}[i] {
			t.Errorf("payload %d = %s", i, in.Payload)
		}
	}
}

func TestAFailedInvokeIsLoggedNotRaised(t *testing.T) {
	f := &fakeAPI{err: errors.New("throttled")}
	Invoker{API: f, Function: "f", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}.Approved(context.Background(), "a", "b")
	if len(f.in) != 2 {
		t.Fatalf("a failed invoke must not stop the next: %d", len(f.in))
	}
}

func TestRunWaitsAndSurfacesReceiptAndFunctionErrors(t *testing.T) {
	ok := &fakeAPI{out: &lambda.InvokeOutput{Payload: []byte(`{"status":"sent"}`)}}
	if err := (Invoker{API: ok, Function: "f"}).Run(context.Background(), "a"); err != nil || ok.in[0].InvocationType != lambdatypes.InvocationTypeRequestResponse {
		t.Fatalf("Run = %v, type %v", err, ok.in[0].InvocationType)
	}
	rc := &fakeAPI{out: &lambda.InvokeOutput{Payload: []byte(`{"receipt_invalid":true}`)}}
	if err := (Invoker{API: rc, Function: "f"}).Run(context.Background(), "a"); !errors.Is(err, ErrReceiptInvalid) {
		t.Fatalf("Run = %v, want ErrReceiptInvalid", err)
	}
	fe := "Unhandled"
	bad := &fakeAPI{out: &lambda.InvokeOutput{FunctionError: &fe, Payload: []byte(`boom`)}}
	if err := (Invoker{API: bad, Function: "f"}).Run(context.Background(), "a"); err == nil || errors.Is(err, ErrReceiptInvalid) {
		t.Fatalf("Run = %v, want a retryable error", err)
	}
	down := &fakeAPI{err: errors.New("down")}
	if err := (Invoker{API: down, Function: "f"}).Run(context.Background(), "a"); err == nil {
		t.Fatal("an invoke error must fail Run")
	}
}
