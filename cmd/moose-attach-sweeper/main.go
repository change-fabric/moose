// Command moose-attach-sweeper deletes email attachment objects older than one
// hour from the private attachments bucket. It runs as an AWS Lambda on an
// EventBridge schedule (every 15 minutes); outside Lambda it sweeps once and
// exits, which suits a manual run.
//
// Each run logs one CloudWatch Embedded Metric Format line, so the age of the
// oldest object left behind becomes the OldestAttachmentAgeSeconds metric that
// the two-hour alarm watches. A failed run returns the error, so Lambda's
// async retry (twice) and then the dead-letter queue take over.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/change-fabric/moose/internal/accounts/store"
	emaildynamo "github.com/change-fabric/moose/internal/accounts/store/dynamo"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/attach"
	"github.com/change-fabric/moose/internal/email/outbox"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const name = "moose-attach-sweeper"

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(name, version)
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	bucket := os.Getenv("MOOSE_EMAIL_ATTACH_BUCKET")
	if bucket == "" {
		log.Error(name + " exiting: MOOSE_EMAIL_ATTACH_BUCKET is not set")
		os.Exit(1)
	}
	handler := func(ctx context.Context) error {
		st, err := openStore(ctx, bucket)
		if err != nil {
			return err
		}
		ob, oerr := openOutboxSweeper(ctx, log)
		ss, serr := openSendSweeper(ctx, log, loadDefaultAWS)
		return invoke(ctx, log, st, steps{send: ss, sendErr: serr, outbox: ob, outboxErr: oerr})
	}
	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		lambda.Start(handler)
		return
	}
	if err := handler(context.Background()); err != nil {
		log.Error(name+" exiting", "err", err)
		os.Exit(1)
	}
}

// steps are the optional sweeps of one invocation, with the errors met
// building them.
type steps struct {
	send      sendSweeper
	sendErr   error
	outbox    outboxSweeper
	outboxErr error
}

// invoke is one Lambda invocation once its dependencies are built. Sends run
// before the outbox, so trust results that recovery records are pushed in the
// same run. Every step runs even when an earlier one failed.
func invoke(ctx context.Context, log *slog.Logger, st attach.Store, s steps) error {
	return errors.Join(run(ctx, log, st, time.Now), s.sendErr, runSends(ctx, log, s.send), s.outboxErr, runOutbox(ctx, log, s.outbox))
}

func openStore(ctx context.Context, bucket string) (attach.Store, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return attach.NewS3(s3.NewFromConfig(cfg), bucket, ""), nil
}

// run sweeps st once and prints the metric line to stdout, where Lambda sends it to CloudWatch Logs.
func run(ctx context.Context, log *slog.Logger, st attach.Store, now func() time.Time) error {
	rep, err := attach.Sweep(ctx, st, now(), attach.MaxAge)
	// The metric goes out even after a failed delete: the objects that stayed
	// are what the alarm must see. It does not go out when listing failed,
	// because then nothing is known.
	if rep.Surveyed {
		fmt.Println(attach.MetricLine(rep, now()))
	}
	log.Info(name+" swept", "listed", rep.Listed, "deleted", rep.Deleted, "remaining", rep.Remaining,
		"oldest_remaining_seconds", int64(rep.OldestRemaining/time.Second))
	if err != nil {
		return errors.Join(errors.New("sweep incomplete"), err)
	}
	return nil
}

// sendSweeper is the native draft-send step: reconcile submitted and unknown
// Microsoft sends and delete the staging drafts of failed and sent ledgers
// (sendflow.Service implements it).
type sendSweeper interface {
	SweepSends(ctx context.Context) (sendflow.SweepReport, error)
}

// openSendSweeper returns the send sweeper, or nil when MOOSE_DYNAMO_TABLE is
// not set (a local run). It is built over the email table alone: post-send
// recovery reads and writes only table rows (ledger, approval, contacts,
// contact batches, audit, outbox) and decrypts nothing, so it needs no KMS key
// and no provider. The native draft-send steps need a provider, so this
// sweeper skips staged rows; with email.microsoft.enabled off none exist, and
// moose-email's scheduled sweep (Terraform's microsoft_enabled) covers them
// once Microsoft is on.
//
// loadAWS loads the AWS config; tests pass one that points at a fake.
func openSendSweeper(ctx context.Context, log *slog.Logger, loadAWS func(context.Context) (aws.Config, error)) (sendSweeper, error) {
	table := os.Getenv("MOOSE_DYNAMO_TABLE")
	if table == "" {
		return nil, nil
	}
	cfg, err := loadAWS(ctx)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return newSendSweeper(emaildynamo.NewStore(dynamodb.NewFromConfig(cfg), table), log), nil
}

func loadDefaultAWS(ctx context.Context) (aws.Config, error) { return awsconfig.LoadDefaultConfig(ctx) }

// newSendSweeper builds the post-send sweeper over st, with no providers.
func newSendSweeper(st store.Store, log *slog.Logger) sendSweeper {
	return &sendflow.Service{Store: st, Log: log}
}

// runSends runs the send step once. A nil sweeper is not an error.
func runSends(ctx context.Context, log *slog.Logger, sw sendSweeper) error {
	if sw == nil {
		return nil
	}
	rep, err := sw.SweepSends(ctx)
	log.Info(name+" swept sends", "examined", rep.Examined, "reconciled", rep.Reconciled, "cleaned", rep.Cleaned,
		"escalated", rep.Escalated, "recovered", rep.Recovered, "abandoned", rep.Abandoned, "deferred", rep.Deferred, "skipped", rep.Skipped, "errors", rep.Errors)
	if err != nil {
		return errors.Join(errors.New("send sweep incomplete"), err)
	}
	return nil
}

// outboxSweeper is the outcome push step: it retries the outbox rows that the
// inline push did not deliver (A8, P1-5). outbox.Runner implements it.
type outboxSweeper interface {
	Sweep(ctx context.Context) (outbox.Report, error)
}

// openOutboxSweeper builds the outbox step from the environment moose-email
// uses: the email table, the public base URL and the approver secret. It
// returns nil without error when none is set, as in a local run; a partial
// setting is an error so a misconfigured sweeper is not silent.
func openOutboxSweeper(ctx context.Context, log *slog.Logger) (outboxSweeper, error) {
	table, base, arn := os.Getenv("MOOSE_DYNAMO_TABLE"), os.Getenv("MOOSE_EMAIL_BASE_URL"), os.Getenv("MOOSE_EMAIL_APPROVER_SECRET_ARN")
	if table == "" && base == "" && arn == "" {
		return nil, nil
	}
	if table == "" || base == "" || arn == "" {
		return nil, errors.New("the outbox step needs MOOSE_DYNAMO_TABLE, MOOSE_EMAIL_BASE_URL and MOOSE_EMAIL_APPROVER_SECRET_ARN together")
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	out, err := secretsmanager.NewFromConfig(cfg).GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(arn)})
	if err != nil {
		return nil, fmt.Errorf("approver secret: %w", err)
	}
	var secret []byte
	switch {
	case out.SecretString != nil:
		secret = []byte(*out.SecretString)
	case out.SecretBinary != nil:
		secret = out.SecretBinary
	default:
		return nil, errors.New("approver secret has no value")
	}
	st := emaildynamo.NewStore(dynamodb.NewFromConfig(cfg), table)
	return &outbox.Runner{Store: st, Push: &api.Client{BaseURL: base, Secret: secret}, Log: log}, nil
}

// runOutbox runs the outbox step once. A nil sweeper is not an error.
func runOutbox(ctx context.Context, log *slog.Logger, sw outboxSweeper) error {
	if sw == nil {
		return nil
	}
	rep, err := sw.Sweep(ctx)
	log.Info(name+" swept outcomes", "examined", rep.Examined, "pushed", rep.Pushed, "waiting", rep.Waiting,
		"failed", rep.Failed, "escalated", rep.Escalated)
	// One EMF line per run: OutcomePushStuck counts rows that crossed seven
	// days this run, which the outcome_push_stuck alarm watches.
	fmt.Println(outboxMetricLine(rep, time.Now()))
	if err != nil {
		return errors.Join(errors.New("outbox sweep incomplete"), err)
	}
	return nil
}

// outboxMetricLine renders the outbox report as one CloudWatch Embedded Metric
// Format line, the same way the attachment metric is published.
func outboxMetricLine(rep outbox.Report, now time.Time) string {
	m := map[string]any{
		"_aws": map[string]any{
			"Timestamp": now.UnixMilli(),
			"CloudWatchMetrics": []map[string]any{{
				"Namespace":  "Moose/Outbox",
				"Dimensions": [][]string{{}},
				"Metrics": []map[string]string{
					{"Name": "OutcomePushStuck", "Unit": "Count"},
					{"Name": "OutcomePushFailed", "Unit": "Count"},
					{"Name": "OutcomePushed", "Unit": "Count"},
				},
			}},
		},
		"OutcomePushStuck":  rep.Escalated,
		"OutcomePushFailed": rep.Failed,
		"OutcomePushed":     rep.Pushed,
	}
	b, _ := json.Marshal(m)
	return string(b)
}
