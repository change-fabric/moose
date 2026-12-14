// Package approvalevent is the handoff from an approval to the code that
// carries it out. Once the approver has committed an approval it invokes the
// moose-email Lambda with an Event naming the request id and nothing else: the
// executor reads everything from its own ledger. The invoke is a courtesy, not
// a dependency. A failed or dropped one never touches the approval, and the
// approval sweeper runs the same Event once a minute until the request settles.
package approvalevent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

// Source marks the event moose-email's Lambda handler runs the executor for.
const Source = "moose.approval"

// Event is the whole payload: the request id and who sent it.
type Event struct {
	Source    string `json:"source"`
	RequestID string `json:"request_id"`
}

// Parse returns the request id of raw when it is an Event.
func Parse(raw []byte) (string, bool) {
	var e Event
	if json.Unmarshal(raw, &e) != nil || e.Source != Source || e.RequestID == "" {
		return "", false
	}
	return e.RequestID, true
}

// API is the part of the Lambda client the invoker uses.
type API interface {
	Invoke(ctx context.Context, in *lambda.InvokeInput, opts ...func(*lambda.Options)) (*lambda.InvokeOutput, error)
}

// Invoker invokes the moose-email function with an Event.
type Invoker struct {
	API      API
	Function string
	Log      *slog.Logger
	// Timeout bounds one invoke call; the default is 5 seconds for the async
	// form (it only queues) and the caller's context for Run.
	Timeout time.Duration
}

func (v Invoker) payload(id string) []byte {
	b, _ := json.Marshal(Event{Source: Source, RequestID: id})
	return b
}

// Approved queues one asynchronous invoke per id (event invocation: Lambda
// retries it twice and then dead-letters it). A failure is logged and dropped.
func (v Invoker) Approved(ctx context.Context, ids ...string) {
	to := v.Timeout
	if to <= 0 {
		to = 5 * time.Second
	}
	for _, id := range ids {
		cctx, cancel := context.WithTimeout(ctx, to)
		_, err := v.API.Invoke(cctx, &lambda.InvokeInput{
			FunctionName: &v.Function, InvocationType: lambdatypes.InvocationTypeEvent, Payload: v.payload(id),
		})
		cancel()
		if err != nil && v.Log != nil {
			v.Log.Warn("approvalevent: invoke failed; the sweeper will run it", "request", id, "err", err.Error())
		}
	}
}

// Run invokes the executor for id and waits for it: the sweeper's backstop.
func (v Invoker) Run(ctx context.Context, id string) error {
	out, err := v.API.Invoke(ctx, &lambda.InvokeInput{
		FunctionName: &v.Function, InvocationType: lambdatypes.InvocationTypeRequestResponse, Payload: v.payload(id),
	})
	if err != nil {
		return err
	}
	if out.FunctionError != nil {
		return fmt.Errorf("executor failed: %s: %s", *out.FunctionError, string(out.Payload))
	}
	var res Result
	if json.Unmarshal(out.Payload, &res) == nil && res.ReceiptInvalid {
		return ErrReceiptInvalid
	}
	return nil
}

// Result is what the executor answers an Event with.
type Result struct {
	Status string `json:"status,omitempty"`
	// ReceiptInvalid means the approval's receipt can never verify (lapsed,
	// mismatched or consumed elsewhere): retrying cannot help, so the sweeper
	// closes the request.
	ReceiptInvalid bool `json:"receipt_invalid,omitempty"`
}

// ErrReceiptInvalid is what Run returns for a Result with ReceiptInvalid.
var ErrReceiptInvalid = errors.New("approvalevent: the approval's receipt cannot verify")
