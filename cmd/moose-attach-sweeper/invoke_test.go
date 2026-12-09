package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/attach/attachtest"
	"github.com/change-fabric/moose/internal/email/outbox"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// order records which step ran when.
type order struct{ steps []string }

type orderedSends struct {
	o   *order
	err error
}

func (s orderedSends) SweepSends(context.Context) (sendflow.SweepReport, error) {
	s.o.steps = append(s.o.steps, "sends")
	return sendflow.SweepReport{}, s.err
}

type orderedOutbox struct{ o *order }

func (s orderedOutbox) Sweep(context.Context) (outbox.Report, error) {
	s.o.steps = append(s.o.steps, "outbox")
	return outbox.Report{}, nil
}

// One invocation runs the send step, then the outbox step, so the trust
// results recovery records go out in the same run; a failed send step still
// lets the outbox run and fails the invocation so Lambda retries.
func TestAnInvocationRunsTheSendStepBeforeTheOutbox(t *testing.T) {
	for _, sendErr := range []error{nil, errors.New("table down")} {
		o := &order{}
		var err error
		captureStdout(t, func() {
			err = invoke(context.Background(), quiet(), attachtest.NewMem(time.Now), steps{send: orderedSends{o: o, err: sendErr}, outbox: orderedOutbox{o: o}})
		})
		if got := strings.Join(o.steps, ","); got != "sends,outbox" {
			t.Fatalf("steps = %q, want sends then outbox", got)
		}
		if (err != nil) != (sendErr != nil) {
			t.Fatalf("err = %v with send error %v", err, sendErr)
		}
	}
}
