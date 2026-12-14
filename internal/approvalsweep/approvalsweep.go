// Package approvalsweep applies approved invite enables and contact trust
// batches without the agent. Both used to take effect only when an agent
// called back (a calendar tool, contacts_status), so an owner who approved
// after the agent had gone saw Approved and no change (#125, #126).
//
// The sweeper Lambda runs Sweep on its tick. It lists the approvals marked at
// creation (store.SweptKind), applies each through the same code the agent's
// call uses, and drops the marker once the approval is settled.
package approvalsweep

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approvalevent"
	"github.com/change-fabric/moose/internal/calendar/inviteflow"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// InviteEnabler is inviteflow.Service's apply of an approved invite enable.
type InviteEnabler interface {
	ApplyEnable(ctx context.Context, a store.Account) (store.Account, bool, error)
}

// TrustApplier is sendflow.Service's apply of an approved contact trust
// batch, the same call contacts_status makes.
type TrustApplier interface {
	ContactsStatus(ctx context.Context, owner, requestID string) (sendflow.ContactsStatusOut, error)
}

// Executor runs the send-on-approval executor for one request id and waits for
// it (approvalevent.Invoker.Run: the same event the approver sends, so the
// sweeper is the backstop for a lost one, not a second code path). It returns
// approvalevent.ErrReceiptInvalid for a receipt that can never verify.
type Executor interface {
	Run(ctx context.Context, requestID string) error
}

// Sweeper applies the marked approvals.
type Sweeper struct {
	store   store.Store
	invites InviteEnabler
	trust   TrustApplier
	exec    Executor
	log     *slog.Logger
}

// WithExecutor lets the sweeper run approved sends, batches and send enables
// (email-send, email-send-batch, account-send-enable). Without one it leaves
// those approvals marked until their time to live ends.
func (s *Sweeper) WithExecutor(e Executor) *Sweeper {
	s.exec = e
	return s
}

func New(st store.Store, invites InviteEnabler, trust TrustApplier, log *slog.Logger) *Sweeper {
	return &Sweeper{store: st, invites: invites, trust: trust, log: log}
}

// Report counts what one Sweep did.
type Report struct {
	Examined int `json:"examined"`
	Applied  int `json:"applied"`
	Settled  int `json:"settled"` // markers dropped: applied, denied, expired or gone
	Waiting  int `json:"waiting"` // still pending at the approver
	// Executed counts sends, batches and enables handed to the executor.
	Executed int `json:"executed"`
	// Failed counts approvals closed because their receipt can never verify
	// (lapsed, mismatched, consumed elsewhere): the owner approved and the
	// change was not made. The approver records the lapse in History itself.
	Failed int `json:"failed"`
	Errors int `json:"errors"` // transient: retried next tick
}

// Reserve is how much of the context's time Sweep leaves for the steps after
// it (the outbox push): it starts no approval once less than this remains.
// It matches sendflow.DefaultSweepReserve.
const Reserve = 60 * time.Second

// Sweep makes one pass. A failed item is logged and counted, and its marker
// stays for the next tick; only a failed listing fails the pass. It stops
// early inside the reserve, leaving the rest for the next tick.
func (s *Sweeper) Sweep(ctx context.Context) (Report, error) {
	var rep Report
	ids, err := s.store.ListApprovalSweep(ctx)
	if err != nil {
		return rep, err
	}
	for _, id := range ids {
		if d, ok := ctx.Deadline(); ctx.Err() != nil || ok && time.Until(d) < Reserve {
			break
		}
		rep.Examined++
		applied, err := s.one(ctx, id, &rep)
		if receiptFailed(err, id) {
			s.log.Warn("approval sweep: receipt failed, closing", "request", id, "err", err.Error())
			if cerr := s.close(ctx, id); cerr != nil {
				rep.Errors++
				s.log.Warn("approval sweep: close", "request", id, "err", cerr.Error())
				continue
			}
			rep.Failed++
			err = nil
		}
		if err != nil {
			rep.Errors++
			s.log.Warn("approval sweep", "request", id, "err", err.Error())
			continue
		}
		if applied {
			rep.Applied++
		}
		settled, err := s.settled(ctx, id)
		if err != nil {
			rep.Errors++
			s.log.Warn("approval sweep: reread", "request", id, "err", err.Error())
			continue
		}
		if !settled {
			rep.Waiting++
			continue
		}
		if err := s.store.DropApprovalSweep(ctx, id); err != nil {
			rep.Errors++
			s.log.Warn("approval sweep: drop marker", "request", id, "err", err.Error())
			continue
		}
		rep.Settled++
	}
	return rep, nil
}

// one applies the approval if it is approved, and reports whether this call
// applied it. An approval already settled, or gone, is left to settled.
func (s *Sweeper) one(ctx context.Context, id string, rep *Report) (bool, error) {
	ap, err := s.store.GetApproval(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if done(ap.Status) && !s.sendInFlight(ctx, ap) {
		return false, nil
	}
	switch ap.Kind {
	case store.KindAccountInviteEnable:
		a, err := s.store.GetAccount(ctx, ap.Owner, ap.AccountID)
		if err != nil {
			return false, err
		}
		if a.InviteEnabled {
			// Already on. A claimed (approved) request is one whose apply
			// wrote the account and stopped before marking it consumed:
			// finish that. A pending one was never needed: close it unused.
			to := store.ApprovalExpired
			if ap.Status == store.ApprovalApproved {
				to = store.ApprovalConsumed
			}
			_, err := s.store.TransitionApproval(ctx, ap.ID, []string{ap.Status}, to, to == store.ApprovalExpired)
			if errors.Is(err, store.ErrInvalidTransition) {
				err = nil
			}
			return false, err
		}
		_, applied, err := s.invites.ApplyEnable(ctx, a)
		return applied, err
	case store.KindContactTrustBatch:
		out, err := s.trust.ContactsStatus(ctx, ap.Owner, ap.ID)
		return err == nil && out.Status == sendflow.ContactsApplied, err
	case store.KindEmailSend, store.KindEmailSendBatch, store.KindAccountSendEnable:
		if s.exec == nil {
			return false, nil
		}
		rep.Executed++
		return false, s.exec.Run(ctx, ap.ID)
	default:
		return false, nil // not a swept kind: settled drops the marker
	}
}

// settled reports whether the approval needs no more sweeping.
func (s *Sweeper) settled(ctx context.Context, id string) (bool, error) {
	ap, err := s.store.GetApproval(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if s.sendInFlight(ctx, ap) {
		return false, nil
	}
	return done(ap.Status) || !store.SweptKind(ap.Kind), nil
}

// sendInFlight reports whether a send approval, though consumed, still has a
// ledger row that has not reached an outcome. Consuming the approval happens
// before dispatch, so a crash or a kill-switch block in between leaves it
// consumed with the send unfinished: the marker stays and the executor runs
// again (it resumes a claimed row, and judges a stale dispatching one unknown)
// until the ledger settles. A read failure counts as in flight, so the marker
// is kept for the next tick.
func (s *Sweeper) sendInFlight(ctx context.Context, ap store.Approval) bool {
	if s.exec == nil || ap.Kind != store.KindEmailSend || ap.Status != store.ApprovalConsumed {
		return false
	}
	row, err := s.store.GetSend(ctx, ap.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		return true
	}
	switch row.State {
	case store.SendClaimed, store.SendDispatching, store.SendStaging:
		return true
	}
	return false
}

// receiptFailed reports whether err is a receipt refusal for request id from
// either apply path. Retrying cannot fix one: the receipt is past its lifetime
// or does not match the stored request. An invite refusal about another of
// the account's requests is not id's: that request is closed on its own turn,
// and id is retried next tick.
func receiptFailed(err error, id string) bool {
	var ie *inviteflow.Error
	var se *sendflow.Error
	return errors.Is(err, approvalevent.ErrReceiptInvalid) || errors.As(err, &ie) && ie.Code == inviteflow.CodeReceipt && ie.Request == id ||
		errors.As(err, &se) && se.Code == sendflow.CodeReceipt
}

// close marks a request whose receipt failed as expired, so neither the
// sweep nor the agent's call tries it again.
func (s *Sweeper) close(ctx context.Context, id string) error {
	_, err := s.store.TransitionApproval(ctx, id, []string{store.ApprovalPending, store.ApprovalApproved}, store.ApprovalExpired, true)
	if errors.Is(err, store.ErrInvalidTransition) {
		return nil // already settled some other way
	}
	return err
}

func done(status string) bool {
	return status == store.ApprovalConsumed || status == store.ApprovalDenied || status == store.ApprovalExpired
}
