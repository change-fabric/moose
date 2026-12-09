// Package outbox pushes the outcomes of approved requests from moose-email to
// the approver (A8, P1-5). The ledger transition that produced an outcome wrote
// an outbox row in the same transaction (internal/accounts/store/outbox.go).
// Drain makes the push inline, right after the transition, and deletes the row
// when it lands. Sweep, which the sweeper runs on a schedule, retries what is
// left with exponential backoff for up to store.OutboxMaxAge and then raises the
// operator alarm. A failed push is logged without any payload and never blocks
// a send: the ledger already says what happened, and the approver catches up.
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
)

// Pusher is the approver client's outcome call.
type Pusher interface {
	PushOutcome(ctx context.Context, id string, in api.OutcomeBody) (api.OutcomeResponse, error)
}

// Backoff bounds. The first retry waits BaseDelay, each further one doubles,
// and no wait exceeds MaxDelay.
const (
	BaseDelay = 30 * time.Second
	MaxDelay  = 6 * time.Hour
	// maxSweep bounds the rows one sweep pass pushes.
	maxSweep = 200
	// InlineBudget is the default total time one Drain may spend. The email
	// Lambda has 29 seconds and a send may already have used 20 of them.
	InlineBudget = 3 * time.Second
)

// Runner pushes outbox rows.
type Runner struct {
	Store store.Outbox
	Push  Pusher
	Now   func() time.Time
	Log   *slog.Logger
	// Budget bounds one inline Drain in total, so a slow approver cannot eat
	// the time a send call needs to return its status; zero means InlineBudget.
	// What is left waits for the sweeper.
	Budget time.Duration
	// Alarm raises the operator alarm; nil logs the error-level alarm line.
	Alarm func(event string, args ...any)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *Runner) logf(msg string, args ...any) {
	if r.Log != nil {
		r.Log.Warn("outbox: "+msg, args...)
	}
}

// Delay is how long to wait after the nth failed attempt (n >= 1).
func Delay(attempts int) time.Duration {
	d := BaseDelay
	for i := 1; i < attempts && d < MaxDelay; i++ {
		d *= 2
	}
	if d > MaxDelay {
		d = MaxDelay
	}
	return d
}

// permanent reports an answer that retrying cannot change: the approver does
// not know the request (it was deleted at 7 days) or will not take the outcome
// for its state. The row is dropped, with a log line.
func permanent(err error) bool {
	var ae *api.Error
	if !errors.As(err, &ae) {
		return false
	}
	switch ae.Status {
	case http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusBadRequest:
		return true
	}
	return false
}

// push sends one row. It returns whether the row is finished (pushed, or
// dropped as permanent) and the error to log.
func (r *Runner) push(ctx context.Context, row store.OutboxRow) (done bool, err error) {
	_, err = r.Push.PushOutcome(ctx, row.RequestID, api.OutcomeBody{State: row.State, Seq: row.Seq, Reason: row.Reason, Reconcile: row.Reconcile, Trust: row.Trust})
	switch {
	case err == nil:
		return true, nil
	case permanent(err):
		r.logf("dropping a row the approver refuses", "request", row.RequestID, "seq", row.Seq, "state", row.State, "err", err.Error())
		return true, nil
	}
	return false, err
}

// Drain pushes the outbox rows of one request, sequence 0 up to upTo, in order,
// and stops at the first failure so the rest wait for the sweeper. It returns
// nothing: a failed push is logged and left for Sweep.
func (r *Runner) Drain(ctx context.Context, requestID string, upTo int64) {
	if r == nil || r.Store == nil || r.Push == nil {
		return
	}
	budget := r.Budget
	if budget <= 0 {
		budget = InlineBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	for seq := int64(0); seq <= upTo; seq++ {
		if ctx.Err() != nil {
			return // out of budget: the sweeper pushes the rest
		}
		row, err := r.Store.GetOutbox(ctx, requestID, seq)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			r.logf("read a row", "request", requestID, "seq", seq, "err", err.Error())
			return
		}
		done, perr := r.push(ctx, row)
		if !done {
			r.fail(ctx, row, perr)
			return
		}
		if err := r.Store.DeleteOutbox(context.WithoutCancel(ctx), requestID, seq); err != nil {
			r.logf("delete a pushed row", "request", requestID, "seq", seq, "err", err.Error())
			return
		}
	}
}

// fail records a failed attempt: one more attempt counted and the next one
// scheduled by backoff.
func (r *Runner) fail(ctx context.Context, row store.OutboxRow, err error) {
	row.Attempts++
	row.Next = r.now().Add(Delay(row.Attempts))
	r.logf("push failed, will retry", "request", row.RequestID, "seq", row.Seq, "state", row.State, "attempts", row.Attempts, "err", err.Error())
	if perr := r.Store.PutOutbox(context.WithoutCancel(ctx), row); perr != nil {
		r.logf("record a failed attempt", "request", row.RequestID, "seq", row.Seq, "err", perr.Error())
	}
}

// alarm raises the operator alarm: Alarm if set, else an error-level log line
// with the stable alarm key the deployment's metric filter turns into one.
func (r *Runner) alarm(kind string, args ...any) {
	switch {
	case r.Alarm != nil:
		r.Alarm(kind, args...)
	case r.Log != nil:
		r.Log.Error("outbox: ALARM "+kind, append([]any{"alarm", kind}, args...)...)
	}
}

// Report counts what one Sweep pass did.
type Report struct {
	Examined  int `json:"examined"`
	Pushed    int `json:"pushed"`
	Waiting   int `json:"waiting"`
	Failed    int `json:"failed"`
	Escalated int `json:"escalated"`
}

// Sweep retries the rows that are due. A row older than store.OutboxMaxAge that
// still fails raises the operator alarm once and is then left alone until its
// TTL deletes it.
func (r *Runner) Sweep(ctx context.Context) (Report, error) {
	var rep Report
	rows, err := r.Store.ListOutbox(ctx)
	if err != nil {
		return rep, errors.Join(errors.New("outbox: list rows"), err)
	}
	now := r.now()
	// Filter before limiting: rows that are alarmed or still backing off must
	// not occupy the window and starve newer rows that are due.
	var due []store.OutboxRow
	for _, row := range rows {
		rep.Examined++
		switch {
		case row.Alarmed:
		case now.Before(row.Next):
			rep.Waiting++
		default:
			due = append(due, row)
		}
	}
	if len(due) > maxSweep {
		due = due[:maxSweep]
	}
	for _, row := range due {
		done, perr := r.push(ctx, row)
		if done {
			if err := r.Store.DeleteOutbox(ctx, row.RequestID, row.Seq); err != nil {
				r.logf("delete a pushed row", "request", row.RequestID, "seq", row.Seq, "err", err.Error())
				rep.Failed++
				continue
			}
			rep.Pushed++
			continue
		}
		rep.Failed++
		if now.Sub(row.Created) >= store.OutboxMaxAge {
			row.Alarmed = true
			if err := r.Store.PutOutbox(ctx, row); err != nil {
				r.logf("record the alarm", "request", row.RequestID, "err", err.Error())
			}
			r.alarm("outcome_push_stuck", "request", row.RequestID, "seq", row.Seq, "state", row.State, "since", row.Created)
			rep.Escalated++
			continue
		}
		r.fail(ctx, row, perr)
	}
	// Rows that could not be pushed yet are not an error: they are retried with
	// backoff, and Failed says how many. Only a store failure fails the sweep.
	return rep, nil
}
