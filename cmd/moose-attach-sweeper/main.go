// Command moose-attach-sweeper deletes email attachment objects older than one
// hour from the private attachments bucket. It runs as an AWS Lambda on an
// EventBridge schedule (every minute); outside Lambda it sweeps once and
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
	"github.com/change-fabric/moose/internal/approvalevent"
	"github.com/change-fabric/moose/internal/approvalsweep"
	"github.com/change-fabric/moose/internal/calendar/inviteflow"
	"log/slog"
	"os"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	lambdasvc "github.com/aws/aws-sdk-go-v2/service/lambda"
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
		svc, verr := openService(ctx)
		ob, oerr := openOutboxSweeper(svc, verr, log)
		as, aerr := openApprovalSweeper(svc, verr, log)
		ss, serr := openSendSweeper(ctx, log, loadDefaultAWS)
		return invoke(ctx, log, st, steps{send: ss, sendErr: serr, approvals: as, approvalsErr: aerr, outbox: ob, outboxErr: oerr})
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
	send         sendSweeper
	sendErr      error
	approvals    approvalSweeper
	approvalsErr error
	outbox       outboxSweeper
	outboxErr    error
}

// invoke is one Lambda invocation once its dependencies are built. Sends and
// approvals run before the outbox, so the outcomes they record are pushed in
// the same run. Every step runs even when an earlier one failed.
func invoke(ctx context.Context, log *slog.Logger, st attach.Store, s steps) error {
	return errors.Join(run(ctx, log, st, time.Now), s.sendErr, runSends(ctx, log, s.send),
		s.approvalsErr, runApprovals(ctx, log, s.approvals), s.outboxErr, runOutbox(ctx, log, s.outbox))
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

// service is what the outbox and approval steps share: the email table and
// the approver client.
type service struct {
	store    store.Store
	approver *api.Client
}

// openService builds it from the environment moose-email uses: the email
// table, the public base URL and the approver secret. It returns nil without
// error when none is set, as in a local run; a partial setting is an error so
// a misconfigured sweeper is not silent.
func openService(ctx context.Context) (*service, error) {
	table, base, arn := os.Getenv("MOOSE_DYNAMO_TABLE"), os.Getenv("MOOSE_EMAIL_BASE_URL"), os.Getenv("MOOSE_EMAIL_APPROVER_SECRET_ARN")
	if table == "" && base == "" && arn == "" {
		return nil, nil
	}
	if table == "" || base == "" || arn == "" {
		return nil, errors.New("the outbox and approval steps need MOOSE_DYNAMO_TABLE, MOOSE_EMAIL_BASE_URL and MOOSE_EMAIL_APPROVER_SECRET_ARN together")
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
	return &service{store: emaildynamo.NewStore(dynamodb.NewFromConfig(cfg), table), approver: &api.Client{BaseURL: base, Secret: secret}}, nil
}

// openOutboxSweeper builds the outcome push step over svc.
func openOutboxSweeper(svc *service, err error, log *slog.Logger) (outboxSweeper, error) {
	if err != nil || svc == nil {
		return nil, err
	}
	return &outbox.Runner{Store: svc.store, Push: svc.approver, Log: log}, nil
}

// approvalSweeper applies approved invite enables and contact trust batches
// that no agent came back for (approvalsweep.Sweeper implements it).
type approvalSweeper interface {
	Sweep(ctx context.Context) (approvalsweep.Report, error)
}

// openApprovalSweeper builds the approval step over svc. It verifies receipts
// as moose-email does, so it needs the same MOOSE_EMAIL_RP_ID and
// MOOSE_EMAIL_RECEIPT_PUBLIC_KEY; with neither set the step is off, and with
// one alone it is an error. Its error is reported once, by the outbox step,
// when svc itself failed.
func openApprovalSweeper(svc *service, err error, log *slog.Logger) (approvalSweeper, error) {
	rpID, key := os.Getenv("MOOSE_EMAIL_RP_ID"), os.Getenv("MOOSE_EMAIL_RECEIPT_PUBLIC_KEY")
	if err != nil || svc == nil || (rpID == "" && key == "") {
		return nil, nil
	}
	if rpID == "" || key == "" {
		return nil, errors.New("the approval step needs MOOSE_EMAIL_RP_ID and MOOSE_EMAIL_RECEIPT_PUBLIC_KEY together")
	}
	sw := newApprovalSweeper(svc.store, svc.approver, []byte(key), rpID, log)
	// With the moose-email function named, the same step runs approved sends and
	// enables the approver's event did not carry out (the backstop of send on
	// approval). The executor runs in moose-email, which holds the mailbox
	// credentials; this role only gains lambda:InvokeFunction on it.
	if fn := os.Getenv("MOOSE_EMAIL_FUNCTION"); fn != "" {
		cfg, err := awsconfig.LoadDefaultConfig(context.Background())
		if err != nil {
			return nil, fmt.Errorf("aws config: %w", err)
		}
		sw.WithExecutor(approvalevent.Invoker{API: lambdasvc.NewFromConfig(cfg), Function: fn, Log: log})
	}
	return sw, nil
}

// newApprovalSweeper wires the invite and contact services the agent's calls
// use, over st and the approver alone: no provider, no sealer.
func newApprovalSweeper(st store.Store, ap inviteflow.Approver, receiptKey []byte, rpID string, log *slog.Logger) *approvalsweep.Sweeper {
	return approvalsweep.New(st,
		&inviteflow.Service{Store: st, Approver: ap, ReceiptKey: receiptKey, RPID: rpID, Log: log},
		&sendflow.Service{Store: st, Approver: ap, ReceiptKey: receiptKey, RPID: rpID, Log: log},
		log)
}

// runApprovals runs the approval step once. A nil sweeper is not an error.
func runApprovals(ctx context.Context, log *slog.Logger, sw approvalSweeper) error {
	if sw == nil {
		return nil
	}
	rep, err := sw.Sweep(ctx)
	log.Info(name+" swept approvals", "examined", rep.Examined, "applied", rep.Applied, "settled", rep.Settled,
		"waiting", rep.Waiting, "executed", rep.Executed, "failed", rep.Failed, "errors", rep.Errors)
	// One EMF line per run: ApprovalsSweepFailed counts approvals closed
	// because their receipt could never verify, which the
	// approvals_sweep_failed alarm watches.
	fmt.Println(approvalsMetricLine(rep, time.Now()))
	if err != nil {
		return errors.Join(errors.New("approval sweep incomplete"), err)
	}
	return nil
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

// approvalsMetricLine renders the approval report as one CloudWatch Embedded
// Metric Format line, like the outbox's.
func approvalsMetricLine(rep approvalsweep.Report, now time.Time) string {
	m := map[string]any{
		"_aws": map[string]any{
			"Timestamp": now.UnixMilli(),
			"CloudWatchMetrics": []map[string]any{{
				"Namespace":  "Moose/Approvals",
				"Dimensions": [][]string{{}},
				"Metrics": []map[string]string{
					{"Name": "ApprovalsSweepFailed", "Unit": "Count"},
					{"Name": "ApprovalsSweepErrors", "Unit": "Count"},
					{"Name": "ApprovalsApplied", "Unit": "Count"},
				},
			}},
		},
		"ApprovalsSweepFailed": rep.Failed,
		"ApprovalsSweepErrors": rep.Errors,
		"ApprovalsApplied":     rep.Applied,
	}
	b, _ := json.Marshal(m)
	return string(b)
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
