package sendflow

import (
	"context"
	"errors"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// Execute is the one order-independent executor behind send on approval. The
// approver's event, the sweeper's backstop and email_send_status all reach the
// same code by request id, so a repeat is a no-op and a lost event costs only
// a minute.
//
//   - A send or batch goes through Status: it applies an approved enable first
//     (or stays waiting_for_enable), claims the ledger row under a lease, writes
//     the dispatching marker (DispatchStarted) just before the provider call,
//     and sends the sealed snapshot. A stale lease with no marker is retried; one
//     with the marker is judged unknown and never resent.
//   - An enable applies the enable, then runs every approved send of the
//     account that was waiting for it.
//
// A request that is gone or not an executable kind is a no-op. A receipt that
// can never verify is returned as a CodeReceipt error so the sweeper closes it.
func (s *Service) Execute(ctx context.Context, requestID string) (StatusOut, error) {
	ap, err := s.Store.GetApproval(ctx, requestID)
	if errors.Is(err, store.ErrNotFound) {
		return StatusOut{}, nil
	}
	if err != nil {
		return StatusOut{}, errf(CodeInternal, "could not read the request")
	}
	switch ap.Kind {
	case store.KindEmailSend, store.KindEmailSendBatch:
		out, err := s.Status(ctx, ap.Owner, requestID)
		if err == nil && out.Status == StatusReceiptInvalid {
			return out, errf(CodeReceipt, "%s", out.Note)
		}
		return out, err
	case store.KindAccountSendEnable:
		return s.executeEnable(ctx, ap)
	}
	return StatusOut{}, nil
}

func (s *Service) executeEnable(ctx context.Context, ap store.Approval) (StatusOut, error) {
	out := s.out(ap, StatusPending, "")
	a, err := s.Store.GetAccount(ctx, ap.Owner, ap.AccountID)
	if err != nil {
		return out, errf(CodeInternal, "could not read the account for this request")
	}
	if !a.SendEnabled {
		fresh, applied, err := s.ApplyEnable(ctx, a)
		if err != nil {
			return out, err
		}
		if !applied && !fresh.SendEnabled {
			return out, nil // not approved yet
		}
		a = fresh
	}
	out.Status = "enabled"
	// Sends approved while the account was off were waiting for this.
	var errs []error
	for _, kind := range []string{store.KindEmailSend, store.KindEmailSendBatch} {
		aps, err := s.Store.FindApprovals(ctx, kind, a.ID)
		if err != nil {
			errs = append(errs, errf(CodeInternal, "could not look up the account's sends"))
			continue
		}
		for _, w := range aps {
			if w.Owner != a.Owner || w.Status != store.ApprovalPending {
				continue
			}
			var se *Error
			if _, err := s.Execute(ctx, w.ID); err != nil && !(errors.As(err, &se) && se.Code == CodeReceipt) {
				errs = append(errs, err) // a bad receipt is that send's own sweep entry to close
			}
		}
	}
	return out, errors.Join(errs...)
}
