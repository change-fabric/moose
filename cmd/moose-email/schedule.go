package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/change-fabric/moose/internal/approvalevent"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

const (
	// scheduledFinishReserve is cut from the Lambda deadline for the sweep's
	// context, so in-flight provider calls are cancelled and the metric line
	// still prints before the 29 second timeout.
	scheduledFinishReserve = 3 * time.Second
	// scheduledSweepReserve is how much of the cut context SweepSends leaves
	// before starting no new row. The 60 second default would start none.
	scheduledSweepReserve = 5 * time.Second
)

// stagedSweeper is the provider-backed staged-send sweep (sendflow.Service).
type stagedSweeper interface {
	SweepSends(ctx context.Context) (sendflow.SweepReport, error)
}

// scheduledSender is the send engine a scheduled event sweeps, with the
// reserve cut to fit the function timeout; nil without one.
func scheduledSender(w *wiring) stagedSweeper {
	if w == nil || w.send == nil {
		return nil
	}
	w.send.SweepReserve = scheduledSweepReserve
	return w.send
}

// sweepContext is ctx with its deadline moved scheduledFinishReserve earlier.
// A context with no deadline is returned unchanged (with a cancel).
func sweepContext(ctx context.Context) (context.Context, context.CancelFunc) {
	dl, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, dl.Add(-scheduledFinishReserve))
}

// approvalExecutor carries out one approved request by id
// (sendflow.Service.Execute).
type approvalExecutor interface {
	Execute(ctx context.Context, requestID string) (sendflow.StatusOut, error)
}

// executor is the send engine as an approvalExecutor; nil without one.
func executor(w *wiring) approvalExecutor {
	if w == nil || w.send == nil {
		return nil
	}
	return w.send
}

// runApproval is the send-on-approval entry point. The approver invokes it
// once the approval is committed, and the approval sweeper invokes it every
// minute until the request settles. A failure the executor can retry is
// returned, so Lambda retries the event and then dead-letters it; a receipt
// that can never verify is reported in the result instead, so nothing retries
// it.
func runApproval(ctx context.Context, ex approvalExecutor, id string, log *slog.Logger) (approvalevent.Result, error) {
	if ex == nil {
		return approvalevent.Result{}, errors.New("approval event: the send engine is not configured")
	}
	out, err := ex.Execute(ctx, id)
	var se *sendflow.Error
	if errors.As(err, &se) && se.Code == sendflow.CodeReceipt {
		log.Warn(serverName+" approval receipt cannot verify", "request", id)
		return approvalevent.Result{Status: out.Status, ReceiptInvalid: true}, nil
	}
	if err != nil {
		log.Warn(serverName+" approval event", "request", id, "err", err.Error())
		return approvalevent.Result{Status: out.Status}, err
	}
	log.Info(serverName+" approval event", "request", id, "status", out.Status)
	return approvalevent.Result{Status: out.Status}, nil
}

// lambdaHandler serves API Gateway requests (synchronous invokes) and, for an
// EventBridge scheduled event (asynchronous), runs the staged-send sweep. An
// approval event (approvalevent.Event) runs the executor for one request.
// Terraform schedules that event only when microsoft_enabled is true. A
// scheduled event with no send engine is an error, so a misconfigured schedule
// fails loudly.
func lambdaHandler(h http.Handler, sw stagedSweeper, ex approvalExecutor, log *slog.Logger, out io.Writer) func(context.Context, json.RawMessage) (any, error) {
	proxy := httpadapter.NewV2(h)
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if id, ok := approvalevent.Parse(raw); ok {
			return runApproval(ctx, ex, id, log)
		}
		var probe struct {
			DetailType string `json:"detail-type"`
		}
		if json.Unmarshal(raw, &probe) == nil && probe.DetailType != "" {
			if sw == nil {
				return nil, errors.New("scheduled sweep: the send engine is not configured")
			}
			sctx, cancel := sweepContext(ctx)
			defer cancel()
			return scheduledSweep(sctx, sw, log, out)
		}
		var req events.APIGatewayV2HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return proxy.ProxyWithContext(ctx, req)
	}
}

// scheduledSweep runs one staged-send sweep and prints one CloudWatch Embedded
// Metric Format line, which the staged-send alarms watch.
func scheduledSweep(ctx context.Context, sw stagedSweeper, log *slog.Logger, out io.Writer) (sendflow.SweepReport, error) {
	rep, err := sw.SweepSends(ctx)
	log.Info(serverName+" swept staged sends", "examined", rep.Examined, "reconciled", rep.Reconciled, "cleaned", rep.Cleaned,
		"escalated", rep.Escalated, "deferred", rep.Deferred, "skipped", rep.Skipped,
		"account_unavailable", rep.AccountUnavailable, "errors", rep.Errors)
	fmt.Fprintln(out, sendMetricLine(rep, time.Now()))
	if err != nil {
		return rep, errors.Join(errors.New("staged send sweep incomplete"), err)
	}
	return rep, nil
}

// sendMetricLine renders the report as one EMF line in Moose/Sends.
// StagedSendsAccountUnavailable counts rows whose account is missing or
// disabled (they stay staged until someone looks), not in-flight skips.
func sendMetricLine(rep sendflow.SweepReport, now time.Time) string {
	m := map[string]any{
		"_aws": map[string]any{
			"Timestamp": now.UnixMilli(),
			"CloudWatchMetrics": []map[string]any{{
				"Namespace": "Moose/Sends",
				// FunctionName keeps deployments sharing an account apart;
				// the alarms filter on it.
				"Dimensions": [][]string{{"FunctionName"}},
				"Metrics": []map[string]string{
					{"Name": "StagedSendsAccountUnavailable", "Unit": "Count"},
					{"Name": "StagedSendsErrors", "Unit": "Count"},
					{"Name": "StagedSendsReconciled", "Unit": "Count"},
					{"Name": "StagedSweepRuns", "Unit": "Count"},
				},
			}},
		},
		"FunctionName": os.Getenv("AWS_LAMBDA_FUNCTION_NAME"),
		// The heartbeat the staged_sweep_silent alarm watches.
		"StagedSweepRuns":               1,
		"StagedSendsAccountUnavailable": rep.AccountUnavailable,
		"StagedSendsErrors":             rep.Errors,
		"StagedSendsReconciled":         rep.Reconciled,
	}
	b, _ := json.Marshal(m)
	return string(b)
}
