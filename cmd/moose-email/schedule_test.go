package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/sendflow"
)

type fakeSweeper struct {
	calls       int
	deadline    time.Time
	hasDeadline bool
	rep         sendflow.SweepReport
	err         error
}

func (f *fakeSweeper) SweepSends(ctx context.Context) (sendflow.SweepReport, error) {
	f.calls++
	f.deadline, f.hasDeadline = ctx.Deadline()
	return f.rep, f.err
}

var scheduledEvent = json.RawMessage(`{"version":"0","detail-type":"Scheduled Event","source":"aws.events","detail":{}}`)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A scheduled event runs the provider-backed sweep once and prints the metric
// line the alarm watches.
func TestScheduledEventRunsStagedSweep(t *testing.T) {
	t.Setenv("AWS_LAMBDA_FUNCTION_NAME", "moose-email-test")
	sw := &fakeSweeper{rep: sendflow.SweepReport{Examined: 3, Reconciled: 1, Skipped: 2, AccountUnavailable: 1}}
	var out bytes.Buffer
	h := lambdaHandler(http.NotFoundHandler(), sw, nil, quietLog(), &out)
	res, err := h(context.Background(), scheduledEvent)
	if err != nil {
		t.Fatal(err)
	}
	if sw.calls != 1 {
		t.Fatalf("sweep ran %d times, want 1", sw.calls)
	}
	if rep, ok := res.(sendflow.SweepReport); !ok || rep.Skipped != 2 {
		t.Fatalf("result = %#v", res)
	}
	var m map[string]any
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatalf("metric line: %v: %q", err, out.String())
	}
	// Only the account-unavailable skip is published, not in-flight skips.
	if m["StagedSendsAccountUnavailable"] != float64(1) || m["StagedSendsReconciled"] != float64(1) || m["StagedSendsSkipped"] != nil {
		t.Errorf("metric line = %s", out.String())
	}
	if m["FunctionName"] != "moose-email-test" || !strings.Contains(out.String(), `"Dimensions":[["FunctionName"]]`) {
		t.Errorf("metric line lacks the FunctionName dimension: %s", out.String())
	}
	if m["StagedSweepRuns"] != float64(1) {
		t.Errorf("no heartbeat in metric line: %s", out.String())
	}
	if !strings.Contains(out.String(), `"Namespace":"Moose/Sends"`) {
		t.Errorf("metric line has no Moose/Sends namespace: %s", out.String())
	}
}

// A failed sweep still publishes its metric and fails the invocation, so the
// email Errors alarm sees it.
func TestScheduledSweepFailureIsAnError(t *testing.T) {
	sw := &fakeSweeper{rep: sendflow.SweepReport{Errors: 1}, err: errors.New("boom")}
	var out bytes.Buffer
	if _, err := lambdaHandler(http.NotFoundHandler(), sw, nil, quietLog(), &out)(context.Background(), scheduledEvent); err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(out.String(), `"StagedSendsErrors":1`) {
		t.Errorf("metric line = %s", out.String())
	}
}

// Without a send engine (Microsoft off, no OAuth server) a scheduled event is
// an error rather than a silent no-op.
func TestScheduledEventWithoutSendEngineFails(t *testing.T) {
	if scheduledSender(nil) != nil || scheduledSender(&wiring{}) != nil {
		t.Fatal("scheduledSender without a send engine is not nil")
	}
	if _, err := lambdaHandler(http.NotFoundHandler(), nil, nil, quietLog(), io.Discard)(context.Background(), scheduledEvent); err == nil {
		t.Fatal("want an error")
	}
}

// The scheduled sweep fits the 29 second timeout: the reserve is cut below it.
func TestScheduledSenderCutsTheReserve(t *testing.T) {
	svc := &sendflow.Service{}
	if got := scheduledSender(&wiring{send: svc}); got != svc {
		t.Fatal("scheduledSender did not return the send engine")
	}
	if svc.SweepReserve != scheduledSweepReserve || scheduledSweepReserve >= 29*time.Second {
		t.Errorf("SweepReserve = %v", svc.SweepReserve)
	}
}

// The sweep runs under the Lambda deadline minus scheduledFinishReserve, so
// provider calls are cancelled in time for the metric line to print.
func TestScheduledSweepContextIsCutBeforeTheLambdaDeadline(t *testing.T) {
	dl := time.Now().Add(29 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), dl)
	defer cancel()
	sw := &fakeSweeper{}
	var out bytes.Buffer
	if _, err := lambdaHandler(http.NotFoundHandler(), sw, nil, quietLog(), &out)(ctx, scheduledEvent); err != nil {
		t.Fatal(err)
	}
	if !sw.hasDeadline || !sw.deadline.Equal(dl.Add(-scheduledFinishReserve)) {
		t.Errorf("sweep deadline = %v (set %v), want %v", sw.deadline, sw.hasDeadline, dl.Add(-scheduledFinishReserve))
	}
	if out.Len() == 0 {
		t.Error("no metric line")
	}
}

// An API Gateway request still reaches the HTTP handler and never the sweep.
func TestHTTPRequestSkipsTheSweep(t *testing.T) {
	sw := &fakeSweeper{}
	hit := false
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hit = true; w.WriteHeader(204) })
	req := json.RawMessage(`{"version":"2.0","rawPath":"/healthz","requestContext":{"http":{"method":"GET","path":"/healthz"}}}`)
	if _, err := lambdaHandler(h, sw, nil, quietLog(), io.Discard)(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if !hit || sw.calls != 0 {
		t.Errorf("hit=%v sweeps=%d", hit, sw.calls)
	}
}
