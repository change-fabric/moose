package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/change-fabric/moose/internal/email/sendflow"
)

// scheduledSweepReserve is the time a scheduled sweep leaves unused before the
// 29 second function timeout. The 60 second default would start no row.
const scheduledSweepReserve = 8 * time.Second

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

// lambdaHandler serves API Gateway requests and, for an EventBridge scheduled
// event, runs the staged-send sweep. Terraform schedules that event only when
// microsoft_enabled is true. A scheduled event with no send engine is an
// error, so a misconfigured schedule fails loudly.
func lambdaHandler(h http.Handler, sw stagedSweeper, log *slog.Logger, out io.Writer) func(context.Context, json.RawMessage) (any, error) {
	proxy := httpadapter.NewV2(h)
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var probe struct {
			DetailType string `json:"detail-type"`
		}
		if json.Unmarshal(raw, &probe) == nil && probe.DetailType != "" {
			if sw == nil {
				return nil, errors.New("scheduled sweep: the send engine is not configured")
			}
			return scheduledSweep(ctx, sw, log, out)
		}
		var req events.APIGatewayV2HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return proxy.ProxyWithContext(ctx, req)
	}
}

// scheduledSweep runs one staged-send sweep and prints one CloudWatch Embedded
// Metric Format line, which the staged-send alarm watches.
func scheduledSweep(ctx context.Context, sw stagedSweeper, log *slog.Logger, out io.Writer) (sendflow.SweepReport, error) {
	rep, err := sw.SweepSends(ctx)
	log.Info(serverName+" swept staged sends", "examined", rep.Examined, "reconciled", rep.Reconciled, "cleaned", rep.Cleaned,
		"escalated", rep.Escalated, "deferred", rep.Deferred, "skipped", rep.Skipped, "errors", rep.Errors)
	fmt.Fprintln(out, sendMetricLine(rep, time.Now()))
	if err != nil {
		return rep, errors.Join(errors.New("staged send sweep incomplete"), err)
	}
	return rep, nil
}

// sendMetricLine renders the report as one EMF line in Moose/Sends.
// StagedSendsSkipped counts rows the provider-backed sweep could not act on
// (account missing or disabled): they stay staged until someone looks.
func sendMetricLine(rep sendflow.SweepReport, now time.Time) string {
	m := map[string]any{
		"_aws": map[string]any{
			"Timestamp": now.UnixMilli(),
			"CloudWatchMetrics": []map[string]any{{
				"Namespace":  "Moose/Sends",
				"Dimensions": [][]string{{}},
				"Metrics": []map[string]string{
					{"Name": "StagedSendsSkipped", "Unit": "Count"},
					{"Name": "StagedSendsErrors", "Unit": "Count"},
					{"Name": "StagedSendsReconciled", "Unit": "Count"},
				},
			}},
		},
		"StagedSendsSkipped":    rep.Skipped,
		"StagedSendsErrors":     rep.Errors,
		"StagedSendsReconciled": rep.Reconciled,
	}
	b, _ := json.Marshal(m)
	return string(b)
}
