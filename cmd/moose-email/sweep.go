package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/change-fabric/moose/internal/config"
	"github.com/change-fabric/moose/internal/email/outbox"
)

// runSweepSends implements `moose-email sweep-sends`: one pass of the native
// draft-send sweep (reconcile submitted and unknown Microsoft sends, delete the
// staging drafts of failed and sent ledgers). It uses the same wiring as the
// server and prints the report as JSON. cmd/moose-attach-sweeper runs the
// post-send part of the same step on its schedule; the native part needs a
// provider (KMS and the Microsoft secret), so it runs here.
func runSweepSends(ctx context.Context, out io.Writer, loadAWS func(context.Context) (aws.Config, error)) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if err := cfg.ValidateEmail(); err != nil {
		return err
	}
	w, err := buildConnect(ctx, cfg, slog.New(slog.NewJSONHandler(os.Stderr, nil)), loadAWS)
	if err != nil {
		return err
	}
	if w == nil || w.send == nil {
		return errors.New("the send engine is not configured (email.base_url and the OAuth server are required)")
	}
	defer w.store.Close()
	rep, err := w.send.SweepSends(ctx)
	b, _ := json.Marshal(rep)
	fmt.Fprintln(out, string(b))
	// The outcome outbox: push what the ledger transitions queued and the inline
	// push did not deliver (A8). It runs here until the sweeper Lambda is given
	// the table and the approver secret.
	var oerr error
	if w.outbox != nil {
		var orep outbox.Report
		orep, oerr = w.outbox.Sweep(ctx)
		ob, _ := json.Marshal(orep)
		fmt.Fprintln(out, string(ob))
	}
	return errors.Join(err, oerr)
}
